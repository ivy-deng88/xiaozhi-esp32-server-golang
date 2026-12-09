package controllers

import (
	"net/http"
	"strings"

	"xiaozhi/manager/backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type DiscussionController struct {
	DB *gorm.DB
}

type DiscussionDeviceItem struct {
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name"`
	NickName      string `json:"nick_name"`
	AgentID       uint   `json:"agent_id"`
	AgentName     string `json:"agent_name"`
	AgentNickname string `json:"agent_nickname"`
}

// ListDiscussionDevices 返回指定设备所属用户下的设备名册，供多设备讨论编排解析昵称。
// GET /api/internal/discussion/devices?device_id=xxx
func (dc *DiscussionController) ListDiscussionDevices(c *gin.Context) {
	deviceID := strings.TrimSpace(c.Query("device_id"))
	if deviceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "device_id parameter is required"})
		return
	}

	var current models.Device
	if err := dc.DB.Where("device_name = ?", deviceID).First(&current).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "device not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query device"})
		return
	}

	var devices []models.Device
	query := dc.DB.Where("activated = ?", true)
	if current.UserID != 0 {
		query = query.Where("user_id = ?", current.UserID)
	} else {
		query = query.Where("id = ?", current.ID)
	}
	if err := query.Order("id ASC").Find(&devices).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query devices"})
		return
	}

	agentIDs := make([]uint, 0, len(devices))
	for _, device := range devices {
		if device.AgentID > 0 {
			agentIDs = appendUniqueUint(agentIDs, device.AgentID)
		}
	}

	agentByID := make(map[uint]models.Agent, len(agentIDs))
	if len(agentIDs) > 0 {
		var agents []models.Agent
		if err := dc.DB.Where("id IN ?", agentIDs).Find(&agents).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query agents"})
			return
		}
		for _, agent := range agents {
			agentByID[agent.ID] = agent
		}
	}

	items := make([]DiscussionDeviceItem, 0, len(devices))
	for _, device := range devices {
		agent := agentByID[device.AgentID]
		items = append(items, DiscussionDeviceItem{
			DeviceID:      device.DeviceName,
			DeviceName:    device.DeviceName,
			NickName:      strings.TrimSpace(device.NickName),
			AgentID:       device.AgentID,
			AgentName:     strings.TrimSpace(agent.Name),
			AgentNickname: strings.TrimSpace(agent.Nickname),
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": gin.H{"devices": items}})
}
