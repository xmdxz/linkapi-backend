package composeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

type actionState struct {
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Started    time.Time `json:"started_at"`
	Completed  time.Time `json:"completed_at"`
	Number     int       `json:"number"`
}

func actionStatus(status, conclusion string, advisory bool) string {
	if status == "completed" {
		switch conclusion {
		case "success":
			return "succeeded"
		case "skipped", "neutral":
			return "skipped"
		case "cancelled":
			if advisory {
				return "warning"
			}
		}
		if advisory {
			return "warning"
		}
		return "failed"
	}
	if status == "in_progress" {
		return "running"
	}
	return "queued"
}

var workflowSteps = map[string]string{
	"Verify the milestone tag and upstream baseline": "tag_validation",
	"Unit tests": "unit_tests", "Integration tests": "integration_tests",
	"Build the release image": "image_build", "Verify the release container": "container_verification",
	"Save the verified image":                     "image_archive",
	"Verify the pinned image and publish to GHCR": "ghcr_push", "Publish the GitHub Release": "release_publish",
}

var advisoryCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

func (d releaseDiscovery) workflowHistory(ctx context.Context, repo string, record func(...Event)) error {
	var historyErr error
	for _, workflow := range []string{"custom-release.yml", "backend-ci.yml"} {
		var runs struct {
			Runs []struct {
				ID        int64     `json:"id"`
				Attempt   int       `json:"run_attempt"`
				Ref       string    `json:"head_branch"`
				Event     string    `json:"event"`
				Status    string    `json:"status"`
				Result    string    `json:"conclusion"`
				CreatedAt time.Time `json:"created_at"`
				UpdatedAt time.Time `json:"updated_at"`
			} `json:"workflow_runs"`
		}
		_, err := d.get(ctx, "/actions/workflows/"+workflow+"/runs?per_page=5", "application/vnd.github+json", func(body io.Reader) error {
			return json.NewDecoder(io.LimitReader(body, 2<<20)).Decode(&runs)
		})
		if err != nil {
			historyErr = errors.Join(historyErr, err)
			continue
		}
		for _, run := range runs.Runs {
			formal := workflow == "custom-release.yml"
			version := strings.TrimPrefix(strings.TrimPrefix(run.Ref, "refs/tags/"), "v")
			if run.ID <= 0 || run.Attempt <= 0 || (formal && (run.Event != "push" || !milestoneVersion(version))) {
				continue
			}
			stage, source := "workflow", "release"
			if !formal {
				stage, version = "branch_ci", ""
			}
			operation := fmt.Sprintf("actions:%d:%d", run.ID, run.Attempt)
			link := fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", repo, run.ID, run.Attempt)
			status := actionStatus(run.Status, run.Result, !formal)
			at := run.CreatedAt
			if run.Status == "completed" && !run.UpdatedAt.IsZero() {
				at = run.UpdatedAt
			}
			events := []Event{{ID: operation + ":" + status, Source: source, Version: version, OperationID: operation,
				Stage: stage, Status: status, Message: "GitHub Actions workflow: " + status + ". See the run for full logs.", URL: link, OccurredAt: at}}
			var jobs struct {
				Jobs []struct {
					actionState
					ID    int64         `json:"id"`
					Steps []actionState `json:"steps"`
				} `json:"jobs"`
			}
			_, err := d.get(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs?per_page=50", run.ID, run.Attempt), "application/vnd.github+json", func(body io.Reader) error {
				return json.NewDecoder(io.LimitReader(body, 2<<20)).Decode(&jobs)
			})
			if err == nil {
				for jobIndex, job := range jobs.Jobs {
					name := job.Name[strings.LastIndex(job.Name, "/")+1:]
					name = strings.TrimSpace(name)
					jobAdvisory := !formal || (run.Status == "completed" && run.Result == "success")
					jobStage := fmt.Sprintf("job_%d", jobIndex+1)
					switch name {
					case "milestone", "test", "frontend", "shell", "golangci-lint", "release-helpers", "package", "publish":
						jobStage = strings.ReplaceAll(name, "-", "_")
					}
					add := func(stepStage string, state actionState, advisory bool) {
						status := actionStatus(state.Status, state.Conclusion, advisory)
						at := state.Completed
						if at.IsZero() {
							at = state.Started
						}
						if at.IsZero() {
							at = run.CreatedAt
						}
						events = append(events, Event{ID: fmt.Sprintf("%s:%d:%s:%s", operation, job.ID, stepStage, status), Source: source, Version: version,
							OperationID: operation, Stage: stepStage, Status: status, Message: "GitHub Actions step: " + stepStage + " — " + status + ".", URL: link, OccurredAt: at})
					}
					add(jobStage, job.actionState, jobAdvisory)
					for _, step := range job.Steps {
						code, marked := strings.CutPrefix(step.Name, "Advisory: ")
						if marked && advisoryCode.MatchString(code) && step.Conclusion == "success" {
							step.Conclusion = "failure"
							add("advisory_"+code, step, true)
						} else if stepStage, known := workflowSteps[step.Name]; known {
							add(stepStage, step, jobAdvisory || job.Conclusion == "success")
						} else if step.Number > 0 && (formal || (step.Status == "completed" && step.Conclusion != "success" && step.Conclusion != "skipped" && step.Conclusion != "neutral")) {
							add(fmt.Sprintf("%s_step_%d", jobStage, step.Number), step, jobAdvisory || job.Conclusion == "success")
						}
					}
				}
			} else {
				historyErr = errors.Join(historyErr, err)
			}
			record(events...)
		}
	}
	return historyErr
}
