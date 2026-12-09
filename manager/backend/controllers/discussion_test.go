package controllers

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"xiaozhi/manager/backend/models"

	"github.com/gin-gonic/gin"
)

func TestListDiscussionDevicesReturnsSameUserRoster(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupAgentDeviceServiceTestDB(t)

	user := createServiceTestUser(t, db, "discussion-user", "user")
	other := createServiceTestUser(t, db, "discussion-other", "user")
	agent := models.Agent{UserID: user.ID, Name: "助手A", Nickname: "小明"}
	if err := db.Create(&agent).Error; err != nil {
		t.Fatalf("create agent: %v", err)
	}
	prefix := fmt.Sprintf("discussion-%d", time.Now().UnixNano())
	deviceA := prefix + "-a"
	deviceB := prefix + "-b"
	deviceC := prefix + "-c"
	for _, device := range []models.Device{
		{UserID: user.ID, AgentID: agent.ID, DeviceCode: prefix + "-1", DeviceName: deviceA, NickName: "小明", Activated: true},
		{UserID: user.ID, AgentID: 0, DeviceCode: prefix + "-2", DeviceName: deviceB, NickName: "小丽", Activated: true},
		{UserID: other.ID, AgentID: 0, DeviceCode: prefix + "-3", DeviceName: deviceC, NickName: "别人", Activated: true},
	} {
		if err := db.Create(&device).Error; err != nil {
			t.Fatalf("create device %s: %v", device.DeviceName, err)
		}
	}

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("GET", "/api/internal/discussion/devices?device_id="+deviceA, nil)

	controller := &DiscussionController{DB: db}
	controller.ListDiscussionDevices(ctx)

	if recorder.Code != 200 {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Data struct {
			Devices []DiscussionDeviceItem `json:"devices"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(response.Data.Devices) != 2 {
		t.Fatalf("devices count = %d, want 2", len(response.Data.Devices))
	}
	if response.Data.Devices[0].DeviceID != deviceA || response.Data.Devices[0].AgentNickname != "小明" {
		t.Fatalf("unexpected first device: %+v", response.Data.Devices[0])
	}
	if response.Data.Devices[1].DeviceID != deviceB || response.Data.Devices[1].NickName != "小丽" {
		t.Fatalf("unexpected second device: %+v", response.Data.Devices[1])
	}
}
