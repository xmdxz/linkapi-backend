package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shopspring/decimal"
)

const (
	SeedanceModel         = "seedance-2.5"
	Seedance26Model       = "seedance-2.6"
	seedance4KResolution  = "4k"
	HappyWanModel         = "happywan-seconds"
	HappyWanPerVideoModel = "happywan"
	SeedanceBodyLimit     = 64 << 20
	SeedanceTaskPrefix    = "video_seedance_"
	seedanceStandard      = "seedance-2.0"
	seedanceFast          = "seedance-2.0-fast"
)

func seedanceModelFamily(model string) string {
	switch model {
	case seedanceStandard, seedanceStandard + "-seconds":
		return seedanceStandard
	case seedanceFast, seedanceFast + "-seconds":
		return seedanceFast
	case HappyWanModel, HappyWanPerVideoModel:
		return HappyWanModel
	default:
		return SeedanceModel
	}
}

// IsHappyWanModel also recognizes the upstream bare name so it cannot be
// accidentally forwarded by another video protocol or a permissive mapping.
func IsHappyWanModel(model string) bool {
	return seedanceModelFamily(strings.ToLower(strings.TrimSpace(model))) == HappyWanModel
}

// IsDirectHappyWanModel accepts only the two exact, non-interchangeable model IDs.
func IsDirectHappyWanModel(model string) bool {
	return model == HappyWanModel || model == HappyWanPerVideoModel
}

type seedanceLimits struct {
	seconds, images, videos, audios, references int
	referenceSeconds                            decimal.Decimal
	allow1080p, allowAudioOnly                  bool
}

func seedanceLimitsForModel(model string) seedanceLimits {
	switch seedanceModelFamily(model) {
	case HappyWanModel:
		return seedanceLimits{45, 50, 10, 10, 70, decimal.New(452, -1), true, false}
	case seedanceStandard, seedanceFast:
		return seedanceLimits{15, 9, 3, 3, 12, decimal.New(302, -1), false, false}
	default:
		return seedanceLimits{30, 30, 10, 10, 50, decimal.New(302, -1), true, true}
	}
}

var seedanceRatios = []string{"16:9", "9:16", "4:3", "3:4", "1:1", "21:9", "adaptive"}
var seedance26Resolutions = []string{"720p", "1080p", seedance4KResolution}
var seedanceSizes = map[string][]string{
	"480p":               {"854x480", "480x854", "640x480", "480x640", "480x480", "1120x480", "adaptive-480p"},
	"720p":               {"1280x720", "720x1280", "960x720", "720x960", "720x720", "1680x720", "adaptive-720p"},
	"1080p":              {"1920x1080", "1080x1920", "1440x1080", "1080x1440", "1080x1080", "2520x1080", "adaptive-1080p"},
	seedance4KResolution: {"3840x2160", "2160x3840", "2880x2160", "2160x2880", "2160x2160", "5040x2160", "adaptive-4k"},
}

type SeedanceRequest struct {
	fields                   map[string]json.RawMessage
	Seconds                  int
	Size                     string
	Resolution               string
	ReferenceVideos          int
	referenceImages          int
	referenceAudios          int
	arkBridge                bool
	ReferenceSecondsEstimate decimal.Decimal
	ClientRequestID          string
	Model                    string
	InboundEndpoint          string
	ClientIP                 string
}

func (r *SeedanceRequest) validateUpstreamModel(model string) error {
	if IsHappyWanModel(model) || IsHappyWanModel(r.Model) {
		if r.arkBridge || !IsDirectHappyWanModel(r.Model) || model != r.Model {
			return errors.New("use happywan or happywan-seconds directly with POST /v1/videos")
		}
	}
	limits := seedanceLimitsForModel(model)
	if r.Seconds > limits.seconds {
		return fmt.Errorf("seconds must be an integer from 4 to %d for this model", limits.seconds)
	}
	if model == Seedance26Model && r.Resolution == "480p" {
		return errors.New("Seedance 2.6 supports only 720p, 1080p and 4K")
	}
	if model != Seedance26Model && r.Resolution == seedance4KResolution {
		return errors.New("4K is only supported by Seedance 2.6")
	}
	if !limits.allow1080p && r.Resolution != "480p" && r.Resolution != "720p" {
		return errors.New("Seedance 2.0 models support only 480p and 720p")
	}
	if r.referenceImages > limits.images || r.ReferenceVideos > limits.videos || r.referenceAudios > limits.audios ||
		r.referenceImages+r.ReferenceVideos+r.referenceAudios > limits.references {
		return fmt.Errorf("this model supports at most %d images, %d videos, %d audio files and %d references in total",
			limits.images, limits.videos, limits.audios, limits.references)
	}
	if !limits.allowAudioOnly && r.referenceAudios > 0 && r.referenceImages == 0 && r.ReferenceVideos == 0 {
		return errors.New("this model requires an image or video with reference audio")
	}
	if r.ReferenceSecondsEstimate.GreaterThan(limits.referenceSeconds) {
		return fmt.Errorf("reference_video_seconds must not exceed %s for this model", limits.referenceSeconds)
	}
	return nil
}

func ParseNewAPISeedanceRequest(contentType string, body []byte) (*SeedanceRequest, error) {
	return parseSeedanceVideoRequest(contentType, body)
}

func ParseSeedanceArkBridgeRequest(body []byte, idempotencyKey string) (*SeedanceRequest, []byte, error) {
	translated, err := translateSeedanceArkRequest(body, idempotencyKey)
	if err != nil {
		return nil, nil, err
	}
	request, err := parseSeedanceVideoRequest("application/json", translated)
	if err == nil {
		if IsHappyWanModel(request.Model) {
			return nil, nil, errors.New("HappyWan requires POST /v1/videos")
		}
		request.arkBridge = true
	}
	return request, translated, err
}

func parseSeedanceVideoRequest(contentType string, body []byte) (*SeedanceRequest, error) {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType != "application/json" {
		return nil, errors.New("Seedance requires application/json")
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(body, &input) != nil || input == nil {
		return nil, errors.New("expected a JSON object")
	}
	for key := range input {
		switch key {
		case "model", "prompt", "seconds", "duration", "size", "resolution", "aspect_ratio",
			"enable_audio", "extra_parameters", "mode", "metadata", "reference_images",
			"reference_image_urls", "reference_videos", "reference_audios", "first_frame", "last_frame", "input_reference", "image", "reference_video_seconds":
		default:
			return nil, errors.New("unsupported Seedance request field")
		}
	}
	model, _ := seedanceString(input["model"])
	if strings.TrimSpace(model) == "" {
		return nil, errors.New("model is required")
	}
	// Preserve the existing parser envelope for Seedance aliases; the selected
	// upstream model gets the final validation before any task is reserved.
	limits := seedanceLimitsForModel(SeedanceModel)
	if IsDirectHappyWanModel(model) {
		limits = seedanceLimitsForModel(model)
	}
	var seconds int
	for _, key := range []string{"seconds", "duration"} {
		if value, ok := input[key]; ok {
			parsed, valid := seedanceSeconds(value, true, limits.seconds)
			if !valid || (seconds != 0 && seconds != parsed) {
				return nil, fmt.Errorf("seconds and duration must agree and be integers from 4 to %d", limits.seconds)
			}
			seconds = parsed
		}
	}
	if seconds == 0 {
		return nil, errors.New("seconds or duration is required")
	}
	if audio, ok := input["enable_audio"]; ok && string(audio) != "true" {
		return nil, errors.New("enable_audio must be true")
	}
	if raw, ok := input["extra_parameters"]; ok {
		var extra map[string]json.RawMessage
		if json.Unmarshal(raw, &extra) != nil || extra == nil || len(extra) > 1 ||
			(len(extra) == 1 && string(extra["enable_audio"]) != "true") {
			return nil, errors.New("extra_parameters may only specify enable_audio=true")
		}
	}

	output := map[string]json.RawMessage{
		"model": seedanceJSON(model), "seconds": seedanceJSON(seconds), "enable_audio": json.RawMessage("true"),
	}
	prompt, ok := seedanceString(input["prompt"])
	if input["prompt"] != nil && !ok {
		return nil, errors.New("prompt must be a string")
	}
	output["prompt"] = seedanceJSON(prompt)
	mode, _ := seedanceString(input["mode"])
	if input["mode"] != nil && mode != "t2v" && mode != "reference" {
		return nil, errors.New("mode must be t2v or reference")
	}

	counts := map[string]int{}
	for _, list := range []struct {
		field, kind string
		max         int
	}{
		{"reference_images", "image", limits.images}, {"reference_videos", "video", limits.videos}, {"reference_audios", "audio", limits.audios},
		{"reference_image_urls", "image", limits.images},
	} {
		raw, exists := input[list.field]
		if !exists {
			continue
		}
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > list.max {
			return nil, fmt.Errorf("%s must be an array of at most %d items", list.field, list.max)
		}
		refs := make([]map[string]string, 0, len(items))
		for _, item := range items {
			ref, err := seedanceReference(item, list.kind)
			if err != nil {
				return nil, err
			}
			refs = append(refs, ref)
		}
		field := list.field
		encoded := seedanceJSON(refs)
		if field == "reference_image_urls" {
			field = "reference_images"
			if previous := output[field]; previous != nil && !bytes.Equal(previous, encoded) {
				return nil, errors.New("reference_images and reference_image_urls conflict")
			}
		}
		output[field] = encoded
		counts[list.kind] = len(refs)
	}
	for _, key := range []string{"first_frame", "input_reference", "image", "last_frame"} {
		if raw, ok := input[key]; ok {
			field := "first_frame"
			if key == "last_frame" {
				field = key
			}
			if output[field] != nil {
				return nil, errors.New("use only one of first_frame, input_reference and image")
			}
			ref, err := seedanceReference(raw, "image")
			if err != nil {
				return nil, err
			}
			output[field] = seedanceJSON(ref)
		}
	}
	hasFrames := output["first_frame"] != nil || output["last_frame"] != nil
	count := counts["image"] + counts["video"] + counts["audio"]
	if hasFrames && count > 0 {
		return nil, errors.New("first/last frames cannot be combined with reference images, videos or audio")
	}
	if (mode == "t2v" && (hasFrames || count > 0)) || (mode == "reference" && (hasFrames || count == 0)) {
		return nil, errors.New("reference media and frames must match the requested mode")
	}
	visual := counts["image"] > 0 || counts["video"] > 0
	promptLimit := 10000
	if hasFrames {
		promptLimit = 5000
	}
	if strings.TrimSpace(prompt) == "" || utf8.RuneCountInString(prompt) > promptLimit {
		return nil, fmt.Errorf("prompt must contain 1 to %d characters and cannot be blank", promptLimit)
	}
	size, resolution, err := seedanceSize(input, mode, visual)
	if err != nil {
		return nil, err
	}
	if resolution == seedance4KResolution {
		// Use the upstream resolution/ratio form so the provider chooses its
		// native 4K pixel dimensions, including for non-16:9 and adaptive.
		output["resolution"] = seedanceJSON(resolution)
		for i, candidate := range seedanceSizes[resolution] {
			if candidate == size {
				output["aspect_ratio"] = seedanceJSON(seedanceRatios[i])
				break
			}
		}
	} else {
		output["size"] = seedanceJSON(size)
	}
	var clientID string
	if raw, exists := input["metadata"]; exists {
		var metadata map[string]json.RawMessage
		if json.Unmarshal(raw, &metadata) != nil || metadata == nil || len(metadata) > 1 {
			return nil, errors.New("invalid metadata")
		}
		if len(metadata) == 1 {
			clientID, ok = seedanceString(metadata["client_request_id"])
			if !ok || clientID == "" || strings.TrimSpace(clientID) != clientID || utf8.RuneCountInString(clientID) > 200 ||
				strings.ContainsAny(clientID, "/\\") || strings.ContainsFunc(clientID, func(char rune) bool { return char < 0x20 || char == 0x7f }) {
				return nil, errors.New("invalid metadata.client_request_id")
			}
		}
	}
	estimate := decimal.Zero
	if raw, exists := input["reference_video_seconds"]; exists {
		var valid bool
		estimate, valid = seedanceNumber(raw)
		if !valid || estimate.GreaterThan(limits.referenceSeconds) || (counts["video"] == 0 && !estimate.IsZero()) {
			return nil, fmt.Errorf("reference_video_seconds must be a number from 0 to %s and requires a reference video when nonzero", limits.referenceSeconds)
		}
	}
	return &SeedanceRequest{fields: output, Seconds: seconds, Size: size, Resolution: resolution, ReferenceVideos: counts["video"],
		referenceImages: counts["image"], referenceAudios: counts["audio"], ReferenceSecondsEstimate: estimate, ClientRequestID: clientID, Model: model}, nil
}

func seedanceSize(fields map[string]json.RawMessage, mode string, visual bool) (string, string, error) {
	size, _ := seedanceString(fields["size"])
	if fields["resolution"] == nil && fields["aspect_ratio"] == nil {
		for resolution, sizes := range seedanceSizes {
			for _, allowed := range sizes {
				if size == allowed {
					return size, resolution, nil
				}
			}
		}
	} else {
		resolution, _ := seedanceString(fields["resolution"])
		ratio, _ := seedanceString(fields["aspect_ratio"])
		if mode != "" && fields["resolution"] != nil && fields["size"] == nil && fields["aspect_ratio"] == nil {
			ratio = "16:9"
			if mode == "reference" && visual {
				ratio = "adaptive"
			}
		}
		resolution = strings.ToLower(strings.TrimSpace(resolution))
		if sizes, ok := seedanceSizes[resolution]; ok {
			for i, allowed := range seedanceRatios {
				if strings.ToLower(strings.TrimSpace(ratio)) == allowed && (fields["size"] == nil || size == sizes[i]) {
					return sizes[i], resolution, nil
				}
			}
		}
	}
	return "", "", errors.New("provide a supported size or matching resolution and aspect_ratio")
}

var seedanceProviderID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,255}$`)
var seedanceBase64 = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
var seedanceDecimal = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]{1,2})?$`)
var seedanceDigits = regexp.MustCompile(`^[0-9]+$`)

func seedanceReference(raw json.RawMessage, kind string) (map[string]string, error) {
	field := kind + "_url"
	ref := map[string]string{}
	if value, ok := seedanceString(raw); ok {
		ref[field] = value
	} else if json.Unmarshal(raw, &ref) != nil || len(ref) != 1 {
		return nil, fmt.Errorf("invalid %s reference", kind)
	}
	value, ok := ref[field]
	if !ok {
		value, ok = ref["url"]
	}
	if !ok {
		return nil, fmt.Errorf("invalid %s reference", kind)
	}
	value = strings.TrimSpace(value)
	if header, encoded, inline := strings.Cut(value, ";base64,"); inline && strings.HasPrefix(value, "data:") {
		allowed := false
		limit := 32 << 20
		switch kind {
		case "image":
			allowed = header == "data:image/png" || header == "data:image/jpeg" || header == "data:image/gif"
		case "video":
			allowed = header == "data:video/mp4"
		case "audio":
			limit = 15 << 20
			switch header {
			case "data:audio/mp3", "data:audio/mpeg":
				header, allowed = "data:audio/mpeg", true
			case "data:audio/x-wav", "data:audio/wav":
				header, allowed = "data:audio/wav", true
			}
		}
		size := len(encoded)/4*3 - (len(encoded) - len(strings.TrimRight(encoded, "=")))
		if !allowed || size <= 0 || size > limit || len(encoded)%4 != 0 || !seedanceBase64.MatchString(encoded) {
			return nil, fmt.Errorf("invalid inline %s reference", kind)
		}
		return map[string]string{field: header + ";base64," + encoded}, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (!strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://")) || parsed.Hostname() == "" ||
		parsed.User != nil || strings.ContainsAny(value, "#\\") || strings.ContainsFunc(value, unicode.IsSpace) {
		return nil, fmt.Errorf("invalid %s reference URL", kind)
	}
	return map[string]string{field: value}, nil
}

func seedanceJSON(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

func seedanceString(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func seedanceNumber(raw json.RawMessage) (decimal.Decimal, bool) {
	if len(raw) > 64 || !seedanceDecimal.Match(raw) {
		return decimal.Zero, false
	}
	value, err := decimal.NewFromString(string(raw))
	return value, err == nil
}

func seedanceSeconds(raw json.RawMessage, allowString bool, maximum int) (int, bool) {
	if value, ok := seedanceString(raw); allowString && ok && seedanceDigits.MatchString(value) {
		raw = []byte(strings.TrimLeft(value, "0"))
	}
	value, ok := seedanceNumber(raw)
	if !ok || !value.IsInteger() || value.LessThan(decimal.NewFromInt(4)) || value.GreaterThan(decimal.NewFromInt(int64(maximum))) {
		return 0, false
	}
	return int(value.IntPart()), true
}

type SeedanceUsage struct {
	Version          int         `json:"version"`
	State            string      `json:"state"`
	Seconds          int         `json:"seconds"`
	ReferenceSeconds json.Number `json:"reference_video_seconds"`
}

type seedanceResponse struct {
	ID             string          `json:"id"`
	TaskID         string          `json:"task_id"`
	Status         string          `json:"status"`
	Size           string          `json:"size"`
	Seconds        json.RawMessage `json:"seconds"`
	Usage          json.RawMessage `json:"usage"`
	Progress       json.RawMessage `json:"progress"`
	Error          json.RawMessage `json:"error"`
	Diagnostic     json.RawMessage `json:"diagnostic"`
	ProviderStatus string          `json:"provider_status"`
	errorCode      string
	errorMessage   string
}

func (r seedanceResponse) taskStatus() string {
	switch r.Status {
	case "completed", "failed", "cancelled":
		return r.Status
	}
	switch r.ProviderStatus {
	case "submission_unknown", "needs_review", "query_blocked":
		return r.ProviderStatus
	default:
		return r.Status
	}
}

func (r seedanceResponse) finalUsage(referenceCount int, model string) *SeedanceUsage {
	limits := seedanceLimitsForModel(model)
	if r.Usage == nil && referenceCount == 0 {
		if seconds, ok := seedanceSeconds(r.Seconds, true, limits.seconds); ok {
			return &SeedanceUsage{1, "final", seconds, "0"}
		}
	}
	var usage struct {
		Version   int
		State     string
		Seconds   json.RawMessage
		Reference json.RawMessage `json:"reference_video_seconds"`
	}
	if json.Unmarshal(r.Usage, &usage) != nil || usage.Version != 1 || usage.State != "final" {
		return nil
	}
	seconds, validSeconds := seedanceSeconds(usage.Seconds, false, limits.seconds)
	reference, validReference := seedanceNumber(usage.Reference)
	minimum := decimal.New(int64(referenceCount)*18, -1)
	if !validSeconds || !validReference || reference.LessThan(minimum) ||
		reference.GreaterThan(limits.referenceSeconds) || (referenceCount == 0 && !reference.IsZero()) {
		return nil
	}
	return &SeedanceUsage{1, "final", seconds, json.Number(reference.String())}
}
