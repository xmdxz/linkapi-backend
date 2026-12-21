package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

type seedanceCostTestStore struct {
	SeedanceTaskStore
	task *SeedanceTask
}

func TestSeedance26SubmissionResolutions(t *testing.T) {
	for _, tc := range []struct{ fields, resolution, ratio string }{
		{`"size":"1280x720"`, "720p", ""},
		{`"size":"1920x1080"`, "1080p", ""},
		{`"resolution":"4K","aspect_ratio":"9:16"`, "4k", "9:16"},
		{`"size":"3840x2160"`, "4k", "16:9"},
		{`"size":"854x480"`, "480p", ""},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			// Validate by resolved model, including an API-facing alias.
			req, err := ParseNewAPISeedanceRequest("application/json", []byte(`{"model":"video-alias","prompt":"waves","seconds":4,`+tc.fields+`}`))
			require.NoError(t, err)
			require.Equal(t, tc.resolution, req.Resolution)
			if tc.resolution == "480p" {
				require.ErrorContains(t, req.validateUpstreamModel(Seedance26Model), "720p, 1080p and 4K")
				require.NoError(t, req.validateUpstreamModel(SeedanceModel))
				return
			}
			require.NoError(t, req.validateUpstreamModel(Seedance26Model))
			if tc.ratio != "" {
				require.ErrorContains(t, req.validateUpstreamModel(SeedanceModel), "only supported by Seedance 2.6")
				require.Error(t, req.validateUpstreamModel(HappyWanModel))
				require.JSONEq(t, `"4k"`, string(req.fields["resolution"]))
				require.JSONEq(t, `"`+tc.ratio+`"`, string(req.fields["aspect_ratio"]))
				require.NotContains(t, req.fields, "size")
			}
		})
	}
	req, _, err := ParseSeedanceArkBridgeRequest([]byte(`{"model":"seedance-2.6","content":[{"type":"text","text":"waves"}],"resolution":"4k","ratio":"16:9","duration":4}`), "")
	require.NoError(t, err)
	require.NoError(t, req.validateUpstreamModel(Seedance26Model))
	require.Equal(t, "16:9", (&SeedanceTask{Resolution: req.Resolution, Size: req.Size}).AspectRatio())
}

func TestSeedance26ExplicitPriceUsesFinalReferenceSeconds(t *testing.T) {
	base, saleRate, costRate := 10.0, 2.52, 1.56
	pricing := &ChannelModelPricing{BillingMode: BillingModeVideo, PerRequestPrice: &base,
		Intervals: []PricingInterval{{TierLabel: "4K", PerRequestPrice: &saleRate}}}
	sale, err := seedanceVideoPricing(pricing, Seedance26Model, "4k")
	require.NoError(t, err)
	pricing.Intervals[0].PerRequestPrice = &costRate
	cost, err := seedanceVideoPricing(pricing, Seedance26Model, "4k")
	require.NoError(t, err)
	response := seedanceResponse{Usage: json.RawMessage(`{"version":1,"state":"final","seconds":4,"reference_video_seconds":2.5}`)}
	usage := response.finalUsage(1, Seedance26Model)
	require.NotNil(t, usage)
	ref := decimal.RequireFromString(usage.ReferenceSeconds.String())
	require.Equal(t, "16.38", sale.total(usage.Seconds, ref).String())
	require.Equal(t, "10.14", cost.total(usage.Seconds, ref).String())
	_, err = seedanceVideoPricing(pricing, Seedance26Model, "720p")
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	require.True(t, seedanceDefaultSupplierPrice(Seedance26Model, "720p").IsZero())
}

func (s seedanceCostTestStore) Get(context.Context, string) (*SeedanceTask, error) {
	return s.task, nil
}

func TestSeedanceUsageCostDetailsUsesSettledSnapshot(t *testing.T) {
	mode := string(BillingModeVideo)
	record := &UsageLog{RequestID: SeedanceTaskPrefix + "cost", UserID: 1, APIKeyID: 2, AccountID: 3, BillingMode: &mode, VideoCount: 1}
	task := &SeedanceTask{
		ID: record.RequestID, UserID: 1, KeyID: 2, AccountID: 3, Status: "completed", CompletedAt: time.Now(),
		Price: decimal.RequireFromString("0.425"), Usage: &SeedanceUsage{Seconds: 4, ReferenceSeconds: "2.5"},
	}
	svc := &SeedanceService{store: seedanceCostTestStore{task: task}}
	details, err := svc.UsageVideoCostDetails(context.Background(), record)
	require.NoError(t, err)
	require.Equal(t, &SeedanceUsageCostDetails{PricePerSecond: "0.425", ReferenceVideoSeconds: "2.5", BillableSeconds: "6.5"}, details)
	record.UserID++
	_, err = svc.UsageVideoCostDetails(context.Background(), record)
	require.ErrorIs(t, err, ErrSeedanceNotFound)
}

func TestSeedanceNewAPICapability(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://example.test"}}
	require.False(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceCreate))
	account.Credentials["openai_capabilities"] = []string{"seedance_newapi"}
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceCreate))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceNewAPI))
	require.False(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
	account.Credentials["openai_capabilities"] = []string{"seedance"}
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceCreate))
	require.False(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceNewAPI))
}

func TestSeedanceChannelVideoTierPrice(t *testing.T) {
	base, tier, zero := 0.40, 0.55, 0.0
	pricing := &ChannelModelPricing{BillingMode: BillingModeVideo, PerRequestPrice: &base, Intervals: []PricingInterval{
		{TierLabel: "720P", PerRequestPrice: &tier}, {TierLabel: "1080p", PerRequestPrice: &zero},
	}}
	price, err := seedanceVideoTierPrice(pricing, "720p", false)
	require.NoError(t, err)
	require.Equal(t, "0.55", price.String())
	price, err = seedanceVideoTierPrice(pricing, "480p", false)
	require.NoError(t, err)
	require.Equal(t, "0.4", price.String())
	_, err = seedanceVideoTierPrice(pricing, "1080p", false)
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	pricing.PerRequestPrice = nil
	_, err = seedanceVideoTierPrice(pricing, "480p", false)
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	pricing.BillingMode = BillingModePerRequest
	_, err = seedanceVideoTierPrice(pricing, "720p", false)
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	_, err = seedanceVideoTierPrice(nil, "720p", false)
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
}

func TestSeedanceArkBridgeTranslatesMediaAndPreservesModel(t *testing.T) {
	request, _, err := ParseSeedanceArkBridgeRequest([]byte(`{
		"model":"managed-model","duration":8,"resolution":"480p","ratio":"9:16","generate_audio":true,
		"content":[{"type":"text","text":"waves"},{"type":"text","text":"at sunset"},
		{"type":"image_url","image_url":{"url":"https://example.test/image.png"},"role":"reference_image"},
		{"type":"video_url","video_url":{"url":"https://example.test/video.mp4"},"role":"reference_video"},
		{"type":"audio_url","audio_url":{"url":"data:audio/mp3;base64,YQ=="},"role":"reference_audio"}]
	}`), "client-task")
	require.NoError(t, err)
	require.Equal(t, "managed-model", request.Model)
	require.Equal(t, "480x854", request.Size)
	require.Equal(t, 8, request.Seconds)
	require.Equal(t, 1, request.ReferenceVideos)
	require.Equal(t, "client-task", request.ClientRequestID)
	require.JSONEq(t, `"waves\nat sunset"`, string(request.fields["prompt"]))
	require.JSONEq(t, `[{"image_url":"https://example.test/image.png"}]`, string(request.fields["reference_images"]))
	require.JSONEq(t, `[{"audio_url":"data:audio/mpeg;base64,YQ=="}]`, string(request.fields["reference_audios"]))
}

func TestSeedanceArkBridgeMapsArkDefaults(t *testing.T) {
	request, _, err := ParseSeedanceArkBridgeRequest([]byte(`{
		"model":"managed-model","content":[{"type":"text","text":"waves"}]
	}`), "")
	require.NoError(t, err)
	require.Equal(t, "adaptive-720p", request.Size)
	require.Equal(t, 5, request.Seconds)

	request, _, err = ParseSeedanceArkBridgeRequest([]byte(`{
		"model":"managed-model","content":[{"type":"text","text":"waves"}],
		"output_format":"mp4","omni_reference_task_type":"auto","return_last_frame":false,"draft":false
	}`), "")
	require.NoError(t, err)
	require.Equal(t, "adaptive-720p", request.Size)
	for _, field := range []string{"output_format", "omni_reference_task_type", "return_last_frame", "draft"} {
		require.NotContains(t, request.fields, field)
	}
}

func TestSeedanceArkBridgeAcceptsFramesAndRejectsIncompatibleOptions(t *testing.T) {
	request, _, err := ParseSeedanceArkBridgeRequest([]byte(`{"model":"seedance-2.5","content":[
		{"type":"text","text":"waves"},
		{"type":"image_url","image_url":{"url":"https://example.test/first.png"}},
		{"type":"image_url","image_url":{"url":"https://example.test/last.png"},"role":"last_frame"}]}`), "")
	require.NoError(t, err)
	require.Equal(t, "adaptive-720p", request.Size)
	require.JSONEq(t, `{"image_url":"https://example.test/first.png"}`, string(request.fields["first_frame"]))
	require.JSONEq(t, `{"image_url":"https://example.test/last.png"}`, string(request.fields["last_frame"]))
	for _, fields := range []string{
		`"generate_audio":false`, `"duration":-1`, `"seed":42`, `"return_last_frame":true`,
		`"output_format":"mov"`, `"omni_reference_task_type":"reference"`, `"omni_reference_task_type":"edit"`,
		`"omni_reference_task_type":"extend"`, `"watermark":false`, `"watermark":true`,
		`"metadata":{"client_request_id":"mismatch"}`,
	} {
		_, _, err := ParseSeedanceArkBridgeRequest([]byte(`{"model":"seedance-2.5","content":[{"type":"text","text":"waves"}],`+fields+`}`), "client-task")
		require.Error(t, err, fields)
	}
}

func TestSeedanceRequestNormalizesSupplierFields(t *testing.T) {
	body := []byte(`{
		"model":"seedance-2.5","prompt":"test","mode":"reference","resolution":"720p","duration":"016",
		"reference_image_urls":["https://example.test/input.png"],
		"reference_videos":[{"video_url":"https://example.test/input.mp4"}],
		"reference_audios":[{"audio_url":"data:audio/mp3;base64,YQ=="}],
		"metadata":{"client_request_id":"sample"}
	}`)
	req, err := ParseNewAPISeedanceRequest("application/json;charset=utf-8", body)
	require.NoError(t, err)
	require.Equal(t, 16, req.Seconds)
	require.Equal(t, "adaptive-720p", req.Size)
	require.Equal(t, "sample", req.ClientRequestID)
	require.Equal(t, 1, req.ReferenceVideos)
	require.JSONEq(t, `[{"image_url":"https://example.test/input.png"}]`, string(req.fields["reference_images"]))
	require.JSONEq(t, `[{"audio_url":"data:audio/mpeg;base64,YQ=="}]`, string(req.fields["reference_audios"]))
	require.Equal(t, "true", string(req.fields["enable_audio"]))
}

func TestSeedanceRequestRejectsUnsupportedInputs(t *testing.T) {
	for _, fields := range []string{
		`"seconds":3`,
		`"seconds":31`,
		`"seconds":4,"duration":5`,
		`"seconds":4,"enable_audio":false`,
		`"seconds":4,"extra_parameters":{"enable_audio":false}`,
		`"seconds":4,"resolution":"480p"`,
		`"seconds":4,"mode":"t2v","reference_videos":[{"video_url":"https://example.test/v.mp4"}]`,
		`"seconds":4,"first_frame":"https://example.test/frame.png","image":"https://example.test/image.png"`,
		`"seconds":4,"reference_videos":[{"video_url":"https://user@example.test/v.mp4"}]`,
	} {
		t.Run(fields, func(t *testing.T) {
			_, err := ParseNewAPISeedanceRequest("application/json", []byte(`{"model":"seedance-2.5","size":"854x480","prompt":"test",`+fields+`}`))
			require.Error(t, err)
		})
	}
	_, err := ParseNewAPISeedanceRequest("multipart/form-data", []byte(`{"model":"seedance-2.5","size":"854x480","prompt":"test","seconds":4}`))
	require.Error(t, err)
}

func TestSeedanceReferenceReservationEstimate(t *testing.T) {
	for _, sample := range []struct {
		name, extra, expected string
	}{
		{"omitted", `,"reference_videos":[{"video_url":"https://example.test/video.mp4"}]`, "0"},
		{"fractional", `,"reference_videos":[{"video_url":"https://example.test/video.mp4"}],"reference_video_seconds":2.5`, "2.5"},
		{"without video", `,"reference_video_seconds":2.5`, ""},
		{"above maximum", `,"reference_videos":[{"video_url":"https://example.test/video.mp4"}],"reference_video_seconds":31`, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			request, err := ParseNewAPISeedanceRequest("application/json", []byte(`{"model":"seedance-2.5","prompt":"test","seconds":4,"size":"854x480"`+sample.extra+`}`))
			if sample.expected == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, sample.expected, request.ReferenceSecondsEstimate.String())
			require.NotContains(t, request.fields, "reference_video_seconds")
		})
	}
}

func TestSeedanceNewAPIModelLimitsAndSupplierPrices(t *testing.T) {
	for _, sample := range []struct{ model, cost480, cost720 string }{
		{seedanceStandard, "0.13", "0.26"}, {seedanceStandard + "-seconds", "0.13", "0.26"},
		{seedanceFast, "0.06", "0.08"}, {seedanceFast + "-seconds", "0.06", "0.08"},
	} {
		t.Run(sample.model, func(t *testing.T) {
			require.Equal(t, sample.cost480, seedanceDefaultSupplierPrice(sample.model, "480p").String())
			require.Equal(t, sample.cost720, seedanceDefaultSupplierPrice(sample.model, "720p").String())
			require.True(t, seedanceDefaultSupplierPrice(sample.model, "1080p").IsZero())
			for _, sampleRequest := range []struct {
				seconds, size, extra string
				valid                bool
			}{
				{"15", "adaptive-720p", "", true},
				{"16", "854x480", "", false},
				{"4", "1920x1080", "", false},
				{"4", "854x480", `,"reference_audios":["https://example.test/a.wav"]`, false},
				{"4", "854x480", `,"reference_videos":["https://example.test/v.mp4"],"reference_audios":["https://example.test/a.wav"]`, true},
				{"4", "854x480", `,"reference_videos":[` + strings.Repeat(`"https://example.test/v.mp4",`, 3) + `"https://example.test/v.mp4"]`, false},
				{"4", "854x480", `,"reference_images":[` + strings.Repeat(`"https://example.test/i.png",`, 8) + `"https://example.test/i.png"],` +
					`"reference_videos":["https://example.test/v.mp4"],"reference_audios":["https://example.test/a.wav","https://example.test/b.wav","https://example.test/c.wav"]`, false},
			} {
				body := `{"model":"public-alias","prompt":"test","seconds":` + sampleRequest.seconds + `,"size":"` + sampleRequest.size + `"` + sampleRequest.extra + `}`
				request, err := ParseNewAPISeedanceRequest("application/json", []byte(body))
				require.NoError(t, err)
				require.NoError(t, request.validateUpstreamModel(SeedanceModel))
				if sampleRequest.valid {
					require.NoError(t, request.validateUpstreamModel(sample.model))
				} else {
					require.Error(t, request.validateUpstreamModel(sample.model))
				}
			}
		})
	}
	require.Equal(t, "0.55", seedanceDefaultSupplierPrice(SeedanceModel, "720p").String())
	var response seedanceResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"version":1,"state":"final","seconds":16,"reference_video_seconds":2.5}}`), &response))
	require.Nil(t, response.finalUsage(1, seedanceFast+"-seconds"))
	require.NotNil(t, response.finalUsage(1, SeedanceModel))
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"version":1,"state":"final","seconds":15,"reference_video_seconds":2.5}}`), &response))
	require.Equal(t, "2.5", response.finalUsage(1, seedanceStandard).ReferenceSeconds.String())
}

func TestSeedanceNewAPIMediaAndPrompt(t *testing.T) {
	const base = `{"model":"seedance-2.5","seconds":4,"size":"854x480",`
	request, err := ParseNewAPISeedanceRequest("application/json", []byte(base+`"prompt":"测试","reference_videos":[{"url":" https://example.test/v.mp4 "}],"reference_audios":["data:audio/x-wav;base64,YQ=="]}`))
	require.NoError(t, err)
	require.JSONEq(t, `[{"video_url":"https://example.test/v.mp4"}]`, string(request.fields["reference_videos"]))
	require.JSONEq(t, `[{"audio_url":"data:audio/wav;base64,YQ=="}]`, string(request.fields["reference_audios"]))
	for _, fields := range []string{
		`"reference_images":["https://example.test/i.png"]`,
		`"prompt":"test","reference_images":[{"asset_id":"asset_00000000000000000000000000000000"}]`,
		`"prompt":"test","reference_images":["https://example.test/i.png#fragment"]`,
		`"prompt":"test","reference_images":["https://user@example.test/i.png"]`,
		`"prompt":"test","first_frame":"https://example.test/i.png","reference_audios":["https://example.test/a.wav"]`,
		`"prompt":"test","metadata":{"client_request_id":""}`,
		`"prompt":"test","metadata":{"client_request_id":" invalid "}`,
		`"prompt":"test","reference_audios":["data:audio/wav;base64,` + strings.Repeat("YWFh", (15<<20)/3+1) + `"]`,
	} {
		_, err := ParseNewAPISeedanceRequest("application/json", []byte(base+fields+`}`))
		require.Error(t, err)
	}
	for _, sample := range []struct {
		extra string
		limit int
	}{
		{"", 10000}, {`,"first_frame":{"url":"https://example.test/i.png"}`, 5000},
	} {
		for _, count := range []int{sample.limit, sample.limit + 1} {
			_, err := ParseNewAPISeedanceRequest("application/json", []byte(base+`"prompt":"`+strings.Repeat("🎬", count)+`"`+sample.extra+`}`))
			if count == sample.limit {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		}
	}
}

func TestSeedanceFinalUsageUsesTrustedSeconds(t *testing.T) {
	for _, tt := range []struct {
		name       string
		references int
		body       string
		want       int
		reference  string
	}{
		{"legacy text", 0, `{"seconds":"4"}`, 4, "0"},
		{"legacy reference", 1, `{"seconds":4}`, 0, ""},
		{"null usage", 0, `{"seconds":4,"usage":null}`, 0, ""},
		{"provisional", 0, `{"seconds":4,"usage":{"version":1,"state":"provisional","seconds":4,"reference_video_seconds":0}}`, 0, ""},
		{"unknown version", 0, `{"usage":{"version":2,"state":"final","seconds":4,"reference_video_seconds":0}}`, 0, ""},
		{"unexpected reference", 0, `{"usage":{"version":1,"state":"final","seconds":4,"reference_video_seconds":2}}`, 0, ""},
		{"missing reference", 1, `{"usage":{"version":1,"state":"final","seconds":4}}`, 0, ""},
		{"below minimum", 2, `{"usage":{"version":1,"state":"final","seconds":4,"reference_video_seconds":2.5}}`, 0, ""},
		{"above maximum", 1, `{"usage":{"version":1,"state":"final","seconds":4,"reference_video_seconds":30.21}}`, 0, ""},
		{"string reference seconds", 1, `{"usage":{"version":1,"state":"final","seconds":4,"reference_video_seconds":"2.5"}}`, 0, ""},
		{"final", 1, `{"usage":{"version":1,"state":"final","seconds":5,"reference_video_seconds":2.5}}`, 5, "2.5"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var response seedanceResponse
			require.NoError(t, json.Unmarshal([]byte(tt.body), &response))
			usage := response.finalUsage(tt.references, SeedanceModel)
			if tt.want == 0 {
				require.Nil(t, usage)
				return
			}
			require.Equal(t, tt.want, usage.Seconds)
			require.Equal(t, tt.reference, usage.ReferenceSeconds.String())
		})
	}
	reference, err := decimal.NewFromString("2.5")
	require.NoError(t, err)
	require.Equal(t, 4.125, seedanceMoney(decimal.NewFromInt(5).Add(reference).Mul(seedanceCost["720p"])))
}

func TestHappyWanRequestLimitsAndOpenAIProtocol(t *testing.T) {
	images := func(count int) string {
		return `[` + strings.Repeat(`"https://example.test/image.png",`, count-1) + `"https://example.test/image.png"]`
	}
	const start = `{"model":"happywan-seconds","prompt":"waves","size":"1920x1080",`
	const video = `,"reference_videos":["https://example.test/clip.mp4"]`
	request, err := ParseNewAPISeedanceRequest("application/json", []byte(start+`"seconds":45,"reference_images":`+images(50)+video+`,"reference_video_seconds":45.2}`))
	require.NoError(t, err)
	require.NoError(t, request.validateUpstreamModel(HappyWanModel))
	require.Equal(t, 45, request.Seconds)
	require.Equal(t, 50, request.referenceImages)
	require.Equal(t, "45.2", request.ReferenceSecondsEstimate.String())
	require.NotContains(t, request.fields, "reference_video_seconds")
	require.Error(t, request.validateUpstreamModel(SeedanceModel))
	for _, fields := range []string{
		`"seconds":46`,
		`"seconds":45,"reference_images":` + images(51),
		`"seconds":45` + video + `,"reference_video_seconds":45.21`,
		`"seconds":45,"enable_audio":false`,
	} {
		_, err := ParseNewAPISeedanceRequest("application/json", []byte(start+fields+`}`))
		require.Error(t, err, fields)
	}
	request, err = ParseNewAPISeedanceRequest("application/json", []byte(start+`"seconds":4,"reference_audios":["https://example.test/input.wav"]}`))
	require.NoError(t, err)
	require.Error(t, request.validateUpstreamModel(HappyWanModel))

	for _, model := range []string{HappyWanModel, "happywan"} {
		body := []byte(`{"model":"` + model + `","content":[{"type":"text","text":"test"}]}`)
		_, err := ParseSeedanceRequest(body)
		require.ErrorContains(t, err, "/v1/videos")
		_, _, err = ParseSeedanceArkBridgeRequest(body, "")
		require.ErrorContains(t, err, "/v1/videos")
	}
	alias, _, err := ParseSeedanceArkBridgeRequest([]byte(`{"model":"alias","content":[{"type":"text","text":"test"}]}`), "")
	require.NoError(t, err)
	require.ErrorContains(t, alias.validateUpstreamModel(HappyWanModel), "/v1/videos")
	alias, err = ParseNewAPISeedanceRequest("application/json", []byte(`{"model":"alias","prompt":"test","size":"854x480","seconds":4}`))
	require.NoError(t, err)
	require.ErrorContains(t, alias.validateUpstreamModel(HappyWanModel), "directly")
}

func TestHappyWanModelsCannotCrossMap(t *testing.T) {
	for _, model := range []string{HappyWanPerVideoModel, HappyWanModel} {
		body := []byte(`{"model":"` + model + `","prompt":"test","size":"854x480","seconds":45}`)
		request, err := ParseNewAPISeedanceRequest("application/json", body)
		require.NoError(t, err)
		require.NoError(t, request.validateUpstreamModel(model))
		for _, other := range []string{HappyWanModel, HappyWanPerVideoModel, "HappyWan", "alias"} {
			if model != other {
				require.Error(t, request.validateUpstreamModel(other))
			}
		}
	}
}

func TestHappyWanPerVideoPricing(t *testing.T) {
	base, rate := 2.5, 0.15
	pricing := &ChannelModelPricing{BillingMode: BillingModeVideo, Intervals: []PricingInterval{
		{TierLabel: "480p", PerRequestPrice: &base},
	}}
	_, err := seedanceVideoPricing(pricing, HappyWanPerVideoModel, "480p")
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	pricing.Intervals[0].ReferenceVideoPerSecondPrice = &rate
	price, err := seedanceVideoPricing(pricing, HappyWanPerVideoModel, "480p")
	require.NoError(t, err)
	require.Equal(t, "2.5", price.total(6, decimal.Zero).String())
	require.Equal(t, "2.5", price.total(45, decimal.Zero).String())
	require.Equal(t, "2.875", price.total(45, decimal.New(25, -1)).String())
}

func TestHappyWanFinalUsageKeepsFractionalReferenceSeconds(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		count      int
		want       string
	}{
		{"final", `{"usage":{"version":1,"state":"final","seconds":45,"reference_video_seconds":45.2}}`, 1, "45.2"},
		{"legacy without reference", `{"seconds":"45"}`, 0, "0"},
		{"legacy with reference", `{"seconds":45}`, 1, ""},
		{"not final", `{"usage":{"version":1,"state":"provisional","seconds":45,"reference_video_seconds":45.2}}`, 1, ""},
		{"duration above max", `{"usage":{"version":1,"state":"final","seconds":46,"reference_video_seconds":45.2}}`, 1, ""},
		{"reference above max", `{"usage":{"version":1,"state":"final","seconds":45,"reference_video_seconds":45.21}}`, 1, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var response seedanceResponse
			require.NoError(t, json.Unmarshal([]byte(tt.body), &response))
			actual := response.finalUsage(tt.count, HappyWanModel)
			require.Nil(t, response.finalUsage(tt.count, SeedanceModel))
			if tt.want == "" {
				require.Nil(t, actual)
				return
			}
			require.NotNil(t, actual)
			require.Equal(t, 45, actual.Seconds)
			require.Equal(t, tt.want, actual.ReferenceSeconds.String())
		})
	}
}

func TestHappyWanRequiresResolutionTier(t *testing.T) {
	fallback, exact := 1.25, 0.30
	pricing := &ChannelModelPricing{BillingMode: BillingModeVideo, PerRequestPrice: &fallback, Intervals: []PricingInterval{
		{TierLabel: "1080p", PerRequestPrice: &exact},
	}}
	price, err := seedanceVideoTierPrice(pricing, "1080p", true)
	require.NoError(t, err)
	require.Equal(t, "0.3", price.String())
	_, err = seedanceVideoTierPrice(pricing, "720p", true)
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	require.True(t, seedanceDefaultSupplierPrice(HappyWanModel, "1080p").IsZero())
}
