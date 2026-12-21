package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanvasModelsDiscoverCompatibleGroupModels(t *testing.T) {
	group := &Group{AllowImageGeneration: true}
	accounts := []Account{
		{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-image-2": "gpt-image-2", "gpt-image-2.6-*": "gpt-image-2.6-*", "gpt-6": "gpt-6"},
		}},
		{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			"base_url": "https://video.example.test", openAIEndpointCapabilitiesCredentialKey: []string{string(OpenAIEndpointCapabilitySeedanceNewAPI)},
			"model_mapping": map[string]any{"seedance-2.5": "seedance-2.5", "video-fast": "seedance-2.5-fast", "gpt-6": "gpt-6"},
		}},
		{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: false, Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-image-1": "gpt-image-1"},
		}},
	}
	require.Equal(t, []CanvasModel{
		{Kind: "image", Model: "gpt-image-2"}, {Kind: "image", Model: "gpt-image-2.6-flare"}, {Kind: "image", Model: "gpt-image-2.6-sunburst"},
		{Kind: "text", Model: "gpt-6"},
		{Kind: "video", Model: "seedance-2.5"}, {Kind: "video", Model: "video-fast"},
	}, canvasModels(group, accounts, "", canvasModelRules{}))
	group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"gpt-image-2.6-flare", "video-fast", "gpt-6"}}
	require.Equal(t, []CanvasModel{{Kind: "image", Model: "gpt-image-2.6-flare"}, {Kind: "text", Model: "gpt-6"}, {Kind: "video", Model: "video-fast"}}, canvasModels(group, accounts, "", canvasModelRules{}))
	require.Empty(t, canvasModels(group, accounts, "gpt-image-2", canvasModelRules{}))
	require.Equal(t, []CanvasModel{{Kind: "text", Model: "gpt-6"}}, canvasModels(group, accounts, "gpt-6", canvasModelRules{}))
	group.AllowImageGeneration = false
	require.Empty(t, canvasModels(group, accounts, "gpt-image-2.6-flare", canvasModelRules{}))
	require.Equal(t, []CanvasModel{{Kind: "video", Model: "video-fast"}}, canvasModels(group, accounts, "video-fast", canvasModelRules{}))
}

func TestCanvasModelsUnmappedSeedanceAccountIsNotImageUpstream(t *testing.T) {
	account := Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
		"base_url": "https://video.example.test", openAIEndpointCapabilitiesCredentialKey: []string{string(OpenAIEndpointCapabilitySeedanceNewAPI)},
	}}
	require.Equal(t, []CanvasModel{{Kind: "video", Model: SeedanceModel}}, canvasModels(&Group{}, []Account{account}, "", canvasModelRules{}))
	require.Empty(t, canvasModels(&Group{}, []Account{account}, "gpt-image-2", canvasModelRules{}))
}

func TestCanvasModelsHappyWanRequiresExplicitVideoRoute(t *testing.T) {
	group := &Group{AllowImageGeneration: true}
	account := Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
		"base_url": "https://video.example.test", openAIEndpointCapabilitiesCredentialKey: []string{string(OpenAIEndpointCapabilitySeedanceNewAPI)},
		"model_mapping": map[string]any{HappyWanModel: HappyWanModel, "alias": HappyWanModel, "happywan": "seedance-2.5"},
	}}
	require.Equal(t, []CanvasModel{{Kind: "video", Model: HappyWanModel}}, canvasModels(group, []Account{account}, "", canvasModelRules{}))
	require.Empty(t, canvasModels(group, []Account{account}, HappyWanModel, canvasModelRules{mapImage: func(string) string { return "seedance-2.5" }}))
	group.AllowImageGeneration = false
	require.Empty(t, canvasModels(group, []Account{account}, HappyWanModel, canvasModelRules{}))
}

func TestCanvasModelsHappyWanPerVideoRequiresCompletePricing(t *testing.T) {
	group := &Group{AllowImageGeneration: true}
	account := Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"base_url": "https://video.example.test", openAIEndpointCapabilitiesCredentialKey: []string{string(OpenAIEndpointCapabilitySeedanceNewAPI)},
			"model_mapping": map[string]any{HappyWanPerVideoModel: HappyWanPerVideoModel}}}
	base, rate := 3.0, 0.2
	price := ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{HappyWanPerVideoModel}, BillingMode: BillingModeVideo}
	for _, resolution := range []string{"480p", "720p", "1080p"} {
		price.Intervals = append(price.Intervals, PricingInterval{TierLabel: resolution, PerRequestPrice: &base, ReferenceVideoPerSecondPrice: &rate})
	}
	channel := &Channel{ModelPricing: []ChannelModelPricing{price}}
	rules := canvasModelRules{channel: channel}
	require.Empty(t, canvasModels(group, []Account{account}, "", rules))
	channel.AccountStatsPricingRules = []AccountStatsPricingRule{{AccountIDs: []int64{42}, Pricing: []ChannelModelPricing{price}}}
	require.Equal(t, []CanvasModel{{Kind: "video", Model: HappyWanPerVideoModel}}, canvasModels(group, []Account{account}, "", rules))
}

func TestCanvasModelsSeedance26RequiresBothCards(t *testing.T) {
	group := &Group{AllowImageGeneration: true}
	account := Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"base_url": "https://video.example.test", openAIEndpointCapabilitiesCredentialKey: []string{string(OpenAIEndpointCapabilitySeedanceNewAPI)},
			"model_mapping": map[string]any{Seedance26Model: Seedance26Model}}}
	rate := 0.39
	price := ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{Seedance26Model}, BillingMode: BillingModeVideo}
	for _, resolution := range seedance26Resolutions {
		price.Intervals = append(price.Intervals, PricingInterval{TierLabel: resolution, PerRequestPrice: &rate})
	}
	channel := &Channel{ModelPricing: []ChannelModelPricing{price}}
	rules := canvasModelRules{channel: channel}
	require.Empty(t, canvasModels(group, []Account{account}, Seedance26Model, rules))
	partial := price.Clone()
	partial.Intervals = partial.Intervals[:2]
	channel.AccountStatsPricingRules = []AccountStatsPricingRule{{AccountIDs: []int64{42}, Pricing: []ChannelModelPricing{partial}}}
	require.Empty(t, canvasModels(group, []Account{account}, Seedance26Model, rules))
	channel.AccountStatsPricingRules[0].Pricing[0] = price
	require.Equal(t, []CanvasModel{{Kind: "video", Model: Seedance26Model}}, canvasModels(group, []Account{account}, Seedance26Model, rules))
}
