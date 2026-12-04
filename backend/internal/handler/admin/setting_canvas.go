package admin

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) GetCanvasSettings(c *gin.Context) {
	settings, err := h.settingService.GetCanvasSettings(c.Request.Context())
	if !response.ErrorFrom(c, err) {
		response.Success(c, settings)
	}
}

func (h *SettingHandler) UpdateCanvasSettings(c *gin.Context) {
	if reason, machine := middleware.MachineCredentialReason(c); machine {
		middleware.AbortWithError(c, http.StatusForbidden, reason, "Canvas settings require an administrator browser session")
		return
	}
	var settings service.CanvasSettings
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	if err := c.ShouldBindJSON(&settings); err != nil {
		response.BadRequest(c, "Invalid Canvas settings")
		return
	}
	settings, err := h.settingService.UpdateCanvasSettings(c.Request.Context(), settings)
	if !response.ErrorFrom(c, err) {
		response.Success(c, settings)
	}
}
