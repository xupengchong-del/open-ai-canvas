package app

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"

	"gorm.io/gorm"
	"yingce/backend/internal/canvas"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
)

// BridgeGenerationRequest 是通过设备接口直接在画布上触发生成的请求。
// NodeID 可选：指定已有节点时把任务绑定到该节点；省略时自动新建一个图片/视频节点。
type BridgeGenerationRequest struct {
	NodeID           string                 `json:"nodeId,omitempty"`
	ExpectedRevision int64                  `json:"expectedRevision,omitempty"`
	ReferenceNodeIDs []string               `json:"referenceNodeIds,omitempty"`
	ReferenceImages  []BridgeReferenceImage `json:"referenceImages,omitempty"`
	Mode             string                 `json:"mode"` // image | video
	Capability       string                 `json:"capability,omitempty"`
	Prompt           string                 `json:"prompt"`
	Model            string                 `json:"model"` // 模型 key、逻辑模型 ID 或标签
	Options          map[string]any         `json:"options,omitempty"`
	Title            string                 `json:"title,omitempty"`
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
	if req.Capability != "" && req.Capability != mode {
		return nil, kernel.BadAuthRequest("capability 与 mode 不一致")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, kernel.BadAuthRequest("提示词不能为空")
	}
	if _, err := bridgeContent(mode, prompt); err != nil {
		return nil, err
	}

	// 先确认画布与节点归属，避免创建出任务却无法回写节点。
	row, err := s.repo.CanvasProjectForUser(device.UserID, canvasID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.NotFound("画布不存在或无权访问")
	}
	if err != nil {
		return nil, err
	}
	if err := checkBridgeRevision(row.Revision, req.ExpectedRevision); err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(row.PayloadJSON), &payload); err != nil {
		return nil, kernel.BadAuthRequest("画布内容无法解析")
	}
	nodes := toSliceMap(payload["nodes"])
	nodeID := strings.TrimSpace(req.NodeID)
	node := bridgeNodeByID(nodes, nodeID)
	if nodeID != "" {
		if node == nil {
			return nil, kernel.NotFound("目标节点不存在: " + nodeID)
		}
		if err := s.checkBridgeTarget(device.UserID, mode, node); err != nil {
			return nil, err
		}
		if err := updateBridgeNode(node, map[string]any{"content": prompt}); err != nil {
			return nil, err
		}
	} else {
		nodeID = "node_" + newID()
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = map[string]string{"image": "图片生成", "video": "视频生成"}[mode]
		}
		node = bridgeNodeTemplate(nodes, nodeID, mode, title, "", prompt)
		nodes = append(nodes, node)
	}
	catalog, err := s.DramaModelCatalog(device.UserID)
	if err != nil {
		return nil, err
	}
	option, ok := findBridgeGenerationOption(catalog, mode, req.Model)
	if !ok {
		return nil, kernel.NotFound("未找到可用模型: " + strings.TrimSpace(req.Model))
	}

	options, err := req.generationOptions(mode)
	if err != nil {
		return nil, err
	}
	input, err := s.bridgeGenerationReferences(device.UserID, req, nodes, toSliceMap(payload["connections"]))
	if err != nil {
		return nil, err
	}
	frontendEnabled, err := s.FeatureEnabled(FeatureFrontendModels)
	if err != nil {
		return nil, err
	}
	logicalRoute := frontendEnabled && option.Choice.LogicalModelID != "" && option.Choice.ChannelID == ""
	config := maps.Clone(options)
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
	metadata := map[string]any{"source": "bridge", "nodeId": nodeID, "sourceNodeId": nodeID}
	if mode == "video" {
		op, err := s.resolveVideoOperation(createReq.LogicalModelID, option.Choice.ChannelID, option.Choice.ModelKey, input)
		if err != nil {
			return nil, err
		}
		if op == "" {
			return nil, ModelCapabilityNotSupported("所选视频模型不支持当前参考素材，请检查模型的生成模式和参考图要求")
		}
		createReq.Operation = op
		metadata["videoEditOperation"] = op
	}
	input["mode"], input["prompt"], input["config"], input["metadata"] = mode, prompt, config, metadata
	input["capabilityOptions"] = options
	createReq.Input = input
	payload["id"], payload["nodes"] = row.ID, nodes
	payload["revision"], payload["expectedRevision"] = row.Revision, row.Revision
	var newRevision int64
	task, err := s.createTaskWithPersistence(device.UserID, createReq, func(task *model.Task, order *model.BillingOrder, policy RuntimePolicySetting) error {
		meta, _ := node["metadata"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
			node["metadata"] = meta
		}
		meta["taskId"], meta["status"] = task.ID, "loading"
		meta["taskStatus"], meta["taskStage"], meta["taskProgress"] = task.Status, task.Stage, task.Progress
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		// 回写冲突必须同时撤销任务和积分预留，提交后才能唤醒调度器。
		err = s.withBridgeCanvasTransaction(device.UserID, policy.Resource, func(h *bridgeCanvasTx, domain *canvas.Service) error {
			if err := createTaskWithStorageQuotaRepository(h.repo, task, order, policy); err != nil {
				return err
			}
			delete(s.taskStorageUsageCache, device.UserID)
			saved, err := domain.UpsertUserCanvasProject(device.UserID, raw)
			newRevision = saved.Revision
			return err
		})
		if err == nil {
			s.wakeTaskDispatcher()
		}
		return err
	})
	if err != nil {
		var cause *ModelError
		if errors.As(err, &cause) && cause.ErrorCode == ErrCodeModelCapabilityNotSupported {
			if issues, ok := cause.Details["capabilityIssues"].([]CapabilityIssue); ok && len(issues) > 0 {
				return nil, NewModelError(cause.ErrorCode, cause.Message+"："+issues[0].Reason).WithDetails(cause.Details)
			}
		}
		return nil, err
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

func (s *Service) checkBridgeTarget(userID, mode string, node map[string]any) error {
	meta, _ := node["metadata"].(map[string]any)
	if meta["locked"] == true || node["locked"] == true {
		return kernel.BadAuthRequest("目标节点已锁定，不能提交生成")
	}
	if stringValue(node["type"]) != mode {
		return kernel.BadAuthRequest("目标节点类型与生成模式不匹配")
	}
	for _, key := range []string{"taskId", "generationTaskId"} {
		if id := stringValue(meta[key]); id != "" {
			task, err := s.repo.TaskForUser(userID, id)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if task != nil && (task.Status == model.TaskStatusQueued || task.Status == model.TaskStatusRunning) {
				return kernel.NewAppError(409, "目标节点已有排队或运行中的任务，请勿重复提交")
			}
		}
	}
	return nil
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
