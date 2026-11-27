package service

import (
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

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
