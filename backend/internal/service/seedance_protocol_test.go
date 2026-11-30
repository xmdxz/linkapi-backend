package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

type seedanceCostTestStore struct {
	SeedanceTaskStore
	task *SeedanceTask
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
	price, err := seedanceVideoTierPrice(pricing, "720p")
	require.NoError(t, err)
	require.Equal(t, "0.55", price.String())
	price, err = seedanceVideoTierPrice(pricing, "480p")
	require.NoError(t, err)
	require.Equal(t, "0.4", price.String())
	_, err = seedanceVideoTierPrice(pricing, "1080p")
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	pricing.PerRequestPrice = nil
	_, err = seedanceVideoTierPrice(pricing, "480p")
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	pricing.BillingMode = BillingModePerRequest
	_, err = seedanceVideoTierPrice(pricing, "720p")
	require.ErrorIs(t, err, ErrSeedancePriceMissing)
	_, err = seedanceVideoTierPrice(nil, "720p")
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
		{"type":"image_url","image_url":{"url":"https://example.test/first.png"}},
		{"type":"image_url","image_url":{"url":"https://example.test/last.png"},"role":"last_frame"}]}`), "")
	require.NoError(t, err)
	require.Equal(t, "adaptive-720p", request.Size)
	require.JSONEq(t, `{"image_url":"https://example.test/first.png"}`, string(request.fields["first_frame"]))
	require.JSONEq(t, `{"image_url":"https://example.test/last.png"}`, string(request.fields["last_frame"]))
	for _, fields := range []string{
		`"generate_audio":false`, `"duration":-1`, `"seed":42`, `"return_last_frame":true`,
		`"output_format":"mov"`, `"omni_reference_task_type":"reference"`, `"omni_reference_task_type":"edit"`,
		`"omni_reference_task_type":"extend"`, `"watermark":false`, `"watermark":true`, `"resolution":"4k"`,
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
			usage := response.finalUsage(tt.references)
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
