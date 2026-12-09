package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	managerhttp "xiaozhi-esp32-server-golang/internal/components/http"
	"xiaozhi-esp32-server-golang/internal/domain/discussion"
	"xiaozhi-esp32-server-golang/internal/util"

	"github.com/spf13/viper"
)

const defaultDiscussionRosterCacheTTL = 60 * time.Second

type deviceRosterCacheEntry struct {
	devices   []discussion.Device
	expiresAt time.Time
}

type deviceRosterClient struct {
	mu    sync.Mutex
	cache map[string]deviceRosterCacheEntry
}

func newDeviceRosterClient() *deviceRosterClient {
	return &deviceRosterClient{cache: make(map[string]deviceRosterCacheEntry)}
}

func (c *deviceRosterClient) List(ctx context.Context, deviceID string) ([]discussion.Device, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, fmt.Errorf("device_id is empty")
	}
	if devices, ok := c.getCached(deviceID); ok {
		return devices, nil
	}

	baseURL := strings.TrimRight(strings.TrimSpace(util.GetBackendURL()), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("manager backend_url is empty")
	}
	client := managerhttp.NewManagerClient(managerhttp.ManagerClientConfig{
		BaseURL:    baseURL,
		AuthToken:  util.GetManagerAuthToken(),
		Timeout:    5 * time.Second,
		MaxRetries: 1,
	})
	raw, err := client.DoRequestRaw(ctx, managerhttp.RequestOptions{
		Method: "GET",
		Path:   "/api/internal/discussion/devices",
		QueryParams: map[string]string{
			"device_id": deviceID,
		},
	})
	if err != nil {
		return nil, err
	}

	var response struct {
		Data struct {
			Devices []discussion.Device `json:"devices"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("解析讨论设备名册失败: %w", err)
	}
	devices := response.Data.Devices
	c.setCached(deviceID, devices)
	return cloneDiscussionDevices(devices), nil
}

func (c *deviceRosterClient) getCached(deviceID string) ([]discussion.Device, bool) {
	ttl := discussionRosterCacheTTL()
	if ttl <= 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.cache[deviceID]
	if !ok || time.Now().After(entry.expiresAt) {
		if ok {
			delete(c.cache, deviceID)
		}
		return nil, false
	}
	return cloneDiscussionDevices(entry.devices), true
}

func (c *deviceRosterClient) setCached(deviceID string, devices []discussion.Device) {
	ttl := discussionRosterCacheTTL()
	if ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.cache[deviceID] = deviceRosterCacheEntry{
		devices:   cloneDiscussionDevices(devices),
		expiresAt: time.Now().Add(ttl),
	}
	c.mu.Unlock()
}

func discussionRosterCacheTTL() time.Duration {
	seconds := viper.GetInt("discussion.roster_cache_seconds")
	if seconds <= 0 {
		return defaultDiscussionRosterCacheTTL
	}
	return time.Duration(seconds) * time.Second
}

func cloneDiscussionDevices(devices []discussion.Device) []discussion.Device {
	if len(devices) == 0 {
		return nil
	}
	cloned := make([]discussion.Device, len(devices))
	copy(cloned, devices)
	return cloned
}
