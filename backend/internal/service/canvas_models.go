package service

import (
	"context"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

type CanvasModel struct {
	Kind  string
	Model string
}

func (s *OpenAIGatewayService) CanvasModels(ctx context.Context, group *Group, requestedModel string) ([]CanvasModel, error) {
	accounts, err := s.accountRepo.ListSchedulableByGroupIDAndPlatform(ctx, group.ID, PlatformOpenAI)
	if err != nil {
		return nil, err
	}
	var channel *Channel
	if s.channelService != nil {
		channel, err = s.channelService.GetChannelForGroup(ctx, group.ID)
		if err != nil {
			return nil, err
		}
	}
	rules := canvasModelRules{channel: channel}
	if channel != nil {
		rules.mapImage = func(model string) string {
			return s.channelService.ResolveChannelMapping(ctx, group.ID, model).MappedModel
		}
		rules.restricted = func(model string) bool {
			return s.checkChannelPricingRestriction(ctx, &group.ID, model)
		}
		rules.upstreamRestricted = func(account *Account, model string) bool {
			return channel.BillingModelSource == BillingModelSourceUpstream &&
				s.isUpstreamModelRestrictedByChannel(ctx, group.ID, account, model, false)
		}
	}
	return canvasModels(group, accounts, requestedModel, rules), nil
}

type canvasModelRules struct {
	channel            *Channel
	mapImage           func(string) string
	restricted         func(string) bool
	upstreamRestricted func(*Account, string) bool
}

func canvasModels(group *Group, accounts []Account, requestedModel string, rules canvasModelRules) []CanvasModel {
	candidates := map[string]bool{}
	if requestedModel != "" {
		candidates[requestedModel] = true
	} else {
		candidates[SeedanceModel] = true
		for _, model := range openai.DefaultModels {
			candidates[model.ID] = true
		}
		if group.ModelAllowlistEnabled() {
			for _, model := range group.ModelAllowlist.Models {
				candidates[model] = true
			}
		}
		for _, account := range accounts {
			for model := range account.GetModelMapping() {
				candidates[model] = true
			}
		}
		if rules.channel != nil {
			for model := range rules.channel.ModelMapping[PlatformOpenAI] {
				candidates[model] = true
			}
			for _, pricing := range rules.channel.ModelPricing {
				if pricing.Platform == PlatformOpenAI {
					for _, model := range pricing.Models {
						candidates[model] = true
					}
				}
			}
		}
	}
	var models []CanvasModel
	for model := range candidates {
		if model == "" || strings.Contains(model, "*") || !group.ModelAllowlist.Allows(model) ||
			(rules.restricted != nil && rules.restricted(model)) {
			continue
		}
		imageModel := model
		if rules.mapImage != nil {
			imageModel = rules.mapImage(model)
		}
		imageCompatible := group.AllowImageGeneration && validateCompatibleImagesModel(model) == nil && validateCompatibleImagesModel(imageModel) == nil
		image, video, text := false, false, false
		for index := range accounts {
			account := &accounts[index]
			if !account.IsSchedulable() || !account.IsModelSupported(model) || (group.RequirePrivacySet && !account.IsPrivacySet()) ||
				(rules.upstreamRestricted != nil && rules.upstreamRestricted(account, model)) {
				continue
			}
			seedance := account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceNewAPI)
			mappedVideo := account.GetMappedModel(model)
			happyWan := group.AllowImageGeneration && IsDirectHappyWanModel(model) && account.GetModelMapping()[model] == model && mappedVideo == model && imageModel == model &&
				(model != HappyWanPerVideoModel || canvasHappyWanPerVideoPriced(rules.channel, group.ID, account))
			if seedance && ((!IsHappyWanModel(model) && isCanvasSeedanceModel(mappedVideo)) || happyWan) {
				video = true
			}
			if !seedance && canvasTextModel(model, imageModel, account.GetMappedModel(imageModel)) && account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions) {
				text = true
			}
			if !imageCompatible || (seedance && !mappingSupportsRequestedModel(account.GetModelMapping(), model)) {
				continue
			}
			mapped := account.GetMappedModel(imageModel)
			request := OpenAIImagesRequest{RequiredCapability: OpenAIImagesCapabilityNative}
			if validateCompatibleImagesModel(mapped) == nil &&
				account.SupportsOpenAIImageCapability(request.RequiredCapabilityForModel(mapped)) &&
				account.SupportsOpenAIImageCapability(request.RequiredCapabilityForModel(imageModel)) &&
				account.SupportsOpenAIImageCapability(request.RequiredCapabilityForModel(model)) {
				image = true
			}
		}
		if image {
			models = append(models, CanvasModel{Kind: "image", Model: model})
		}
		if video {
			models = append(models, CanvasModel{Kind: "video", Model: model})
		}
		if text && !image && !video {
			models = append(models, CanvasModel{Kind: "text", Model: model})
		}
	}
	slices.SortFunc(models, func(left, right CanvasModel) int {
		if left.Kind != right.Kind {
			return strings.Compare(left.Kind, right.Kind)
		}
		return strings.Compare(left.Model, right.Model)
	})
	return models
}

// The hosted UI offers all three resolutions. Don't advertise the new model
// until every tier has both a sale price and an explicit supplier cost.
func canvasHappyWanPerVideoPriced(channel *Channel, groupID int64, account *Account) bool {
	if channel == nil {
		return false
	}
	sale := channel.GetModelPricingByPlatform(PlatformOpenAI, HappyWanPerVideoModel)
	var cost *ChannelModelPricing
	for _, rule := range channel.AccountStatsPricingRules {
		if matchAccountStatsRule(&rule, account.ID, groupID) {
			if cost = findPricingForModel(rule.Pricing, account.Platform, HappyWanPerVideoModel); cost != nil {
				break
			}
		}
	}
	for _, resolution := range []string{"480p", "720p", "1080p"} {
		if _, err := seedanceVideoPricing(sale, HappyWanPerVideoModel, resolution); err != nil {
			return false
		}
		if _, err := seedanceVideoPricing(cost, HappyWanPerVideoModel, resolution); err != nil {
			return false
		}
	}
	return true
}

func canvasTextModel(names ...string) bool {
	for _, name := range names {
		name = strings.ToLower(name)
		if validateCompatibleImagesModel(name) == nil || isCanvasSeedanceModel(name) || IsHappyWanModel(name) || strings.Contains(name, "embedding") ||
			strings.Contains(name, "audio") || strings.Contains(name, "whisper") || strings.Contains(name, "tts") ||
			strings.Contains(name, "realtime") || strings.Contains(name, "sora") || strings.Contains(name, "moderation") {
			return false
		}
	}
	return true
}

func isCanvasSeedanceModel(model string) bool {
	model = strings.ToLower(model)
	return strings.HasPrefix(model, "seedance-") || strings.HasPrefix(model, "doubao-seedance-")
}
