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
	"Verify the milestone tag and upstream baseline":         "tag_validation",
	"Require successful branch CI for the release commit":    "branch_ci_gate",
	"Prepare official release merge and annotated milestone": "upstream_prepare",
	"Push the merge and milestone atomically":                "upstream_push",
	"Unit tests": "unit_tests", "Integration tests": "integration_tests",
	"Build the release image": "image_build", "Verify the release container": "container_verification",
	"Save the verified image":                     "image_archive",
	"Verify the pinned image and publish to GHCR": "ghcr_push", "Publish the GitHub Release": "release_publish",
}

var advisoryCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

func (d releaseDiscovery) workflowHistory(ctx context.Context, repo string, since time.Time, record func(...Event)) error {
	var historyErr error
	for _, workflow := range []string{"custom-release.yml", "backend-ci.yml", "check-upstream-release.yml"} {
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
			upstream := workflow == "check-upstream-release.yml"
			version := strings.TrimPrefix(strings.TrimPrefix(run.Ref, "refs/tags/"), "v")
			if run.ID <= 0 || run.Attempt <= 0 || run.CreatedAt.Before(since) || (formal && (run.Event != "push" || !milestoneVersion(version))) ||
				(upstream && (run.Ref != productionBranch || (run.Event != "schedule" && run.Event != "workflow_dispatch"))) {
				continue
			}
			stage, source := "workflow", "release"
			if upstream {
				stage, source, version = "upstream_sync", "upstream", ""
			} else if !formal {
				stage, version = "branch_ci", ""
			}
			blockingWorkflow := formal || upstream
			operation := fmt.Sprintf("actions:%d:%d", run.ID, run.Attempt)
			link := fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", repo, run.ID, run.Attempt)
			status := actionStatus(run.Status, run.Result, !blockingWorkflow)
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
					jobAdvisory := !blockingWorkflow || (run.Status == "completed" && run.Result == "success")
					jobStage := fmt.Sprintf("job_%d", jobIndex+1)
					switch name {
					case "milestone", "test", "frontend", "shell", "golangci-lint", "release-helpers", "package", "publish", "check":
						jobStage = strings.ReplaceAll(name, "-", "_")
					}
					add := func(stepStage string, state actionState, advisory bool) {
						status := actionStatus(state.Status, state.Conclusion, advisory)
						message := "GitHub Actions step: " + stepStage + " — " + status + "."
						if status == "failed" {
							switch stepStage {
							case "upstream_prepare":
								message = "Could not check or merge the official release. See the run for details."
							case "upstream_push":
								message = "Could not push the merged branch and milestone tag. See the run for details."
							}
						}
						at := state.Completed
						if at.IsZero() {
							at = state.Started
						}
						if at.IsZero() {
							at = run.CreatedAt
						}
						events = append(events, Event{ID: fmt.Sprintf("%s:%d:%s:%s", operation, job.ID, stepStage, status), Source: source, Version: version,
							OperationID: operation, Stage: stepStage, Status: status, Message: message, URL: link, OccurredAt: at})
					}
					add(jobStage, job.actionState, jobAdvisory)
					for _, step := range job.Steps {
						code, marked := strings.CutPrefix(step.Name, "Advisory: ")
						if marked && advisoryCode.MatchString(code) && step.Conclusion == "success" {
							step.Conclusion = "failure"
							add("advisory_"+code, step, true)
						} else if stepStage, known := workflowSteps[step.Name]; known {
							add(stepStage, step, jobAdvisory || job.Conclusion == "success")
						} else if step.Number > 0 && (blockingWorkflow || (step.Status == "completed" && step.Conclusion != "success" && step.Conclusion != "skipped" && step.Conclusion != "neutral")) {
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
