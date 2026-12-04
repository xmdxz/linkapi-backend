package handler

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (h *OpenAIGatewayHandler) CanvasModels(ctx context.Context, group *service.Group, model string) ([]service.CanvasModel, error) {
	return h.gatewayService.CanvasModels(ctx, group, model)
}
