package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
)

// BridgeGenerationRequest 是通过设备接口直接在画布上触发生成的请求。
// NodeID 可选：指定已有节点时把任务绑定到该节点；省略时自动新建一个图片/视频节点。
type BridgeGenerationRequest struct {
	NodeID  string         `json:"nodeId,omitempty"`
	Mode    string         `json:"mode"` // image | video
	Prompt  string         `json:"prompt"`
	Model   string         `json:"model"` // 模型 key、逻辑模型 ID 或标签
	Options map[string]any `json:"options,omitempty"`
	Title   string         `json:"title,omitempty"`
}

// BridgeRunGeneration 用绑定的设备身份在指定画布上创建生成任务并回绑到节点。
// 生成仍然走统一的 CreateTask 准入/校验/计费链路，画布数据只更新节点的任务元数据。
func (s *Service) BridgeRunGeneration(device *model.BridgeDevice, canvasID string, req BridgeGenerationRequest) (map[string]any, error) {
	if err := s.requireActiveBridgeDevice(device); err != nil {
		return nil, err
	}
	canvasID = strings.TrimSpace(canvasID)
	if canvasID == "" {
		return nil, kernel.BadAuthRequest("缺少画布 ID")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "image" && mode != "video" {
		return nil, kernel.BadAuthRequest("mode 必须是 image 或 video")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, kernel.BadAuthRequest("提示词不能为空")
	}

	// 先确认画布与节点归属，避免创建出任务却无法回写节点。
	row, err := s.repo.CanvasProjectForUser(device.UserID, canvasID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.NotFound("画布不存在或无权访问")
	}
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(row.PayloadJSON), &payload); err != nil {
		return nil, kernel.BadAuthRequest("画布内容无法解析")
	}
	nodes := toSliceMap(payload["nodes"])
	nodeIndex := -1
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID != "" {
		for i := range nodes {
			if stringValue(nodes[i]["id"]) == nodeID {
				nodeIndex = i
				break
			}
		}
		if nodeIndex < 0 {
			return nil, kernel.NotFound("目标节点不存在: " + nodeID)
		}
	}

	catalog, err := s.DramaModelCatalog(device.UserID)
	if err != nil {
		return nil, err
	}
	option, ok := findBridgeGenerationOption(catalog, mode, req.Model)
	if !ok {
		return nil, kernel.NotFound("未找到可用模型: " + strings.TrimSpace(req.Model))
	}

	options := map[string]any{}
	for key, value := range req.Options {
		options[key] = value
	}
	frontendEnabled, err := s.FeatureEnabled(FeatureFrontendModels)
	if err != nil {
		return nil, err
	}
	logicalRoute := frontendEnabled && option.Choice.LogicalModelID != "" && option.Choice.ChannelID == ""
	config := map[string]any{}
	for key, value := range options {
		config[key] = value
	}
	createReq := CreateTaskRequest{
		ProjectID: canvasID,
		Type:      "canvas_" + mode,
		Operation: mode,
		Prompt:    prompt,
		Model:     option.Choice.ModelKey,
	}
	if logicalRoute {
		createReq.LogicalModelID = option.Choice.LogicalModelID
	} else {
		if strings.TrimSpace(option.Choice.ChannelID) == "" || strings.TrimSpace(option.Choice.ModelKey) == "" {
			return nil, kernel.BadAuthRequest("模型缺少可用的渠道配置")
		}
		config["channelId"] = option.Choice.ChannelID
		config["channelModelKey"] = option.Choice.ModelKey
		config["model"] = option.Choice.ModelKey
	}
	metadata := map[string]any{"source": "bridge"}
	if nodeID != "" {
		metadata["nodeId"] = nodeID
	}
	if len(options) > 0 {
		createReq.Input = map[string]any{
			"mode": mode, "prompt": prompt, "config": config, "capabilityOptions": options, "metadata": metadata,
		}
	} else {
		createReq.Input = map[string]any{"mode": mode, "prompt": prompt, "config": config, "metadata": metadata}
	}

	// 自动建节点时先把 nodeID 放进 metadata，供画布页面按 nodeId 找回任务。
	if nodeID == "" {
		nodeID = "node_" + newID()
		metadata["nodeId"] = nodeID
	}
	createReq.Input["metadata"] = metadata

	task, err := s.CreateTask(device.UserID, createReq)
	if err != nil {
		return nil, err
	}

	if nodeIndex < 0 {
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = map[string]string{"image": "图片生成", "video": "视频生成"}[mode]
		}
		pos := computeBridgeNewNodePosition(nodes, "", len(nodes))
		nodes = append(nodes, map[string]any{
			"id":       nodeID,
			"type":     mode,
			"title":    sanitizeBridgeText(title, 120, "新节点"),
			"content":  "",
			"position": pos,
		})
		nodeIndex = len(nodes) - 1
	}
	node := nodes[nodeIndex]
	meta, _ := node["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["taskId"] = task.ID
	meta["status"] = "loading"
	meta["taskStatus"] = task.Status
	meta["taskStage"] = task.Stage
	meta["taskProgress"] = task.Progress
	node["metadata"] = meta
	nodes[nodeIndex] = node

	payload["nodes"] = nodes
	payload["revision"] = row.Revision
	payload["expectedRevision"] = row.Revision
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if _, err := s.UpsertUserCanvasProject(device.UserID, raw); err != nil {
		return nil, fmt.Errorf("任务 %s 已创建，但节点回写失败: %w", task.ID, err)
	}
	var newRevision int64
	if updated, _ := s.repo.CanvasProjectForUser(device.UserID, canvasID); updated != nil {
		newRevision = updated.Revision
	}
	return map[string]any{
		"canvasId": canvasID,
		"nodeId":   nodeID,
		"revision": newRevision,
		"task": map[string]any{
			"id":       task.ID,
			"type":     task.Type,
			"status":   task.Status,
			"stage":    task.Stage,
			"progress": task.Progress,
			"model":    option.Choice.ModelKey,
			"prompt":   prompt,
		},
	}, nil
}

// findBridgeGenerationOption 在模型目录中按逻辑模型 ID、模型 key、标签或 channelId::modelKey 匹配。
func findBridgeGenerationOption(catalog DramaModelCatalog, mode, ref string) (DramaModelOption, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return DramaModelOption{}, false
	}
	list := catalog.Options[mode]
	for _, opt := range list {
		if opt.Choice.LogicalModelID == ref {
			return opt, true
		}
	}
	for _, opt := range list {
		if opt.Choice.ModelKey == ref || opt.Label == ref || (opt.Choice.ChannelID != "" && opt.Choice.ChannelID+"::"+opt.Choice.ModelKey == ref) {
			return opt, true
		}
	}
	return DramaModelOption{}, false
}
