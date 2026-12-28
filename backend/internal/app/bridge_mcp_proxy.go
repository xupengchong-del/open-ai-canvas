package app

import (
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
)

// BridgeMCPCanvasSummary exposes compact metadata so local Codex / Claude Code
// never pulls megabyte canvas blobs into context unless explicitly requested.
type BridgeMCPCanvasSummary struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Revision        int64  `json:"revision"`
	NodeCount       int    `json:"nodeCount"`
	ConnectionCount int    `json:"connectionCount"`
	UpdatedAt       string `json:"updatedAt"`
}

type BridgeMCPCanvasOpRequest struct {
	ExpectedRevision int64            `json:"expectedRevision"`
	Ops              []map[string]any `json:"ops"`
}

// BridgeMCPListCanvases serves `yingce-bridge mcp` using the bound device identity.
func (s *Service) BridgeMCPListCanvases(device *model.BridgeDevice, limit int) ([]BridgeMCPCanvasSummary, error) {
	if err := s.requireLocalBridgeEnabled(); err != nil {
		return nil, err
	}
	if device == nil || device.Status != "active" {
		return nil, kernel.Unauthorized("设备未授权")
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	page, err := s.UserCanvasProjectsPage(device.UserID, 1, limit, "", "", "updated")
	if err != nil {
		return nil, err
	}
	out := make([]BridgeMCPCanvasSummary, 0, len(page.Projects))
	for _, item := range page.Projects {
		title := item.Title
		if title == "" {
			title = item.ID
		}
		out = append(out, BridgeMCPCanvasSummary{
			ID:        item.ID,
			Title:     title,
			Revision:  item.Revision,
			NodeCount: item.NodeCount,
			UpdatedAt: item.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
		})
	}
	return out, nil
}

func (s *Service) BridgeMCPGetCanvas(device *model.BridgeDevice, canvasID string) (map[string]any, error) {
	if err := s.requireLocalBridgeEnabled(); err != nil {
		return nil, err
	}
	if device == nil || device.Status != "active" {
		return nil, kernel.Unauthorized("设备未授权")
	}
	row, err := s.repo.CanvasProjectForUser(device.UserID, strings.TrimSpace(canvasID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.NotFound("画布不存在或无权访问")
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		ID          string           `json:"id"`
		Name        string           `json:"name"`
		Title       string           `json:"title"`
		Nodes       []map[string]any `json:"nodes"`
		Connections []map[string]any `json:"connections"`
	}
	_ = json.Unmarshal([]byte(row.PayloadJSON), &doc)
	nodes := make([]map[string]any, 0, min(len(doc.Nodes), 80))
	for i, n := range doc.Nodes {
		if i >= 80 {
			break
		}
		content := ""
		if c, ok := n["content"].(string); ok {
			content = truncateRunes(c, 240)
		}
		nodes = append(nodes, map[string]any{
			"id":       n["id"],
			"type":     n["type"],
			"title":    n["title"],
			"content":  content,
			"position": n["position"],
		})
	}
	title := doc.Title
	if title == "" {
		title = doc.Name
	}
	return map[string]any{
		"id":              row.ID,
		"title":           title,
		"revision":        row.Revision,
		"nodeCount":       len(doc.Nodes),
		"connectionCount": len(doc.Connections),
		"truncatedNodes":  len(doc.Nodes) > 80,
		"nodes":           nodes,
		"connections":     doc.Connections[:min(len(doc.Connections), 120)],
	}, nil
}

// bridgeCanvasConnection 生成画布前端使用的标准连线对象。字段必须是 fromNodeId/toNodeId：
// 前端画布同步 rebase 会按端点过滤连线，写成 from/to/source/target 会被当成无效连线回写清空。
func bridgeCanvasConnection(fromID, toID string) map[string]any {
	return map[string]any{
		"id":              "conn_" + newID(),
		"fromNodeId":      fromID,
		"toNodeId":        toID,
		"fromAnchorRatio": 0.5,
		"toAnchorRatio":   0.5,
	}
}

func canvasNodeExists(nodes []map[string]any, id string) bool {
	for _, node := range nodes {
		if stringValue(node["id"]) == id {
			return true
		}
	}
	return false
}

func bridgeConnectionEndpoints(conn map[string]any) (string, string) {
	from := firstNonEmpty(strings.TrimSpace(stringValue(conn["fromNodeId"])), strings.TrimSpace(stringValue(conn["from"])))
	to := firstNonEmpty(strings.TrimSpace(stringValue(conn["toNodeId"])), strings.TrimSpace(stringValue(conn["to"])))
	return from, to
}

func canvasConnectionExists(conns []map[string]any, fromID, toID string) bool {
	for _, conn := range conns {
		from, to := bridgeConnectionEndpoints(conn)
		if from == fromID && to == toID {
			return true
		}
	}
	return false
}

func bridgeConnectionTouches(conn map[string]any, nodeID string) bool {
	from, to := bridgeConnectionEndpoints(conn)
	return from == nodeID || to == nodeID
}

func mergeBridgeNodePosition(current any, next any) any {
	nextPos, ok := next.(map[string]any)
	if !ok {
		return next
	}
	merged := map[string]any{}
	if curPos, ok := current.(map[string]any); ok {
		for k, v := range curPos {
			merged[k] = v
		}
	}
	for k, v := range nextPos {
		merged[k] = v
	}
	return merged
}

func (s *Service) BridgeMCPApplyCanvasOps(device *model.BridgeDevice, canvasID string, req BridgeMCPCanvasOpRequest) (map[string]any, error) {
	if err := s.requireLocalBridgeEnabled(); err != nil {
		return nil, err
	}
	if device == nil || device.Status != "active" {
		return nil, kernel.Unauthorized("设备未授权")
	}
	if len(req.Ops) == 0 || len(req.Ops) > 25 {
		return nil, kernel.BadAuthRequest("ops 数量必须在 1 到 25 之间")
	}
	row, err := s.repo.CanvasProjectForUser(device.UserID, strings.TrimSpace(canvasID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.NotFound("画布不存在或无权访问")
	}
	if err != nil {
		return nil, err
	}
	if req.ExpectedRevision > 0 && row.Revision != req.ExpectedRevision {
		return nil, kernel.NewAppError(409, "画布版本已更新，请先重新读取画布状态再提交修改")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(row.PayloadJSON), &payload); err != nil {
		return nil, kernel.BadAuthRequest("画布内容无法解析")
	}
	nodes := toSliceMap(payload["nodes"])
	conns := toSliceMap(payload["connections"])
	applied := 0
	for _, op := range req.Ops {
		opType, _ := op["type"].(string)
		switch opType {
		case "add_node":
			nodeID := strings.TrimSpace(stringValue(op["nodeId"]))
			if nodeID == "" {
				nodeID = "node_" + newID()
			}
			nodeType := strings.TrimSpace(stringValue(op["nodeType"]))
			if nodeType == "" {
				nodeType = "text"
			}
			pos := op["position"]
			if pos == nil {
				pos = computeBridgeNewNodePosition(nodes, stringValue(op["afterNodeId"]), applied)
			}
			node := map[string]any{
				"id":       nodeID,
				"type":     nodeType,
				"title":    sanitizeBridgeText(stringValue(op["title"]), 120, "新节点"),
				"content":  truncateRunes(stringValue(op["content"]), 32000),
				"position": pos,
			}
			if resID := strings.TrimSpace(stringValue(op["resourceId"])); resID != "" {
				res, resErr := s.repo.ResourceForUser(device.UserID, resID)
				if resErr != nil {
					return nil, kernel.NotFound("绑定的资源不存在或无权访问: " + resID)
				}
				node["resourceId"] = res.ID
				node["mimeType"] = res.MimeType
				if res.Width > 0 && res.Height > 0 {
					node["width"] = res.Width
					node["height"] = res.Height
				}
				if res.DurationMs > 0 {
					node["durationMs"] = res.DurationMs
				}
			}
			if meta, ok := op["metadata"].(map[string]any); ok && len(meta) > 0 {
				node["metadata"] = meta
			}
			nodes = append(nodes, node)
			if fromID := strings.TrimSpace(stringValue(op["connectFrom"])); fromID != "" {
				if !canvasNodeExists(nodes, fromID) {
					return nil, kernel.NotFound("连线起点节点不存在: " + fromID)
				}
				conns = append(conns, bridgeCanvasConnection(fromID, nodeID))
			}
			applied++
		case "update_node":
			targetID := strings.TrimSpace(stringValue(op["nodeId"]))
			patch, _ := op["patch"].(map[string]any)
			if targetID == "" || patch == nil {
				return nil, kernel.BadAuthRequest("update_node 必须提供 nodeId 和 patch")
			}
			found := false
			for i := range nodes {
				if stringValue(nodes[i]["id"]) == targetID {
					for _, k := range []string{"title", "content"} {
						if v, ok := patch[k]; ok {
							if sVal, ok := v.(string); ok && k == "content" {
								v = truncateRunes(sVal, 8000)
							}
							nodes[i][k] = v
						}
					}
					if v, ok := patch["position"]; ok {
						nodes[i]["position"] = mergeBridgeNodePosition(nodes[i]["position"], v)
					}
					found = true
					break
				}
			}
			if !found {
				return nil, kernel.NotFound("目标节点不存在: " + targetID)
			}
			applied++
		case "connect_nodes":
			// 兼容旧客户端用 from/to 作为别名；存储一律写标准字段 fromNodeId/toNodeId。
			fromID := firstNonEmpty(strings.TrimSpace(stringValue(op["fromNodeId"])), strings.TrimSpace(stringValue(op["from"])))
			toID := firstNonEmpty(strings.TrimSpace(stringValue(op["toNodeId"])), strings.TrimSpace(stringValue(op["to"])))
			if fromID == "" || toID == "" {
				return nil, kernel.BadAuthRequest("connect_nodes 必须提供 fromNodeId 和 toNodeId")
			}
			if fromID == toID {
				return nil, kernel.BadAuthRequest("节点不能连接到自身")
			}
			if !canvasNodeExists(nodes, fromID) {
				return nil, kernel.NotFound("连线起点节点不存在: " + fromID)
			}
			if !canvasNodeExists(nodes, toID) {
				return nil, kernel.NotFound("连线终点节点不存在: " + toID)
			}
			if !canvasConnectionExists(conns, fromID, toID) {
				conns = append(conns, bridgeCanvasConnection(fromID, toID))
			}
			applied++
		case "delete_node":
			targetID := strings.TrimSpace(stringValue(op["nodeId"]))
			filtered := nodes[:0]
			for _, n := range nodes {
				if stringValue(n["id"]) != targetID {
					filtered = append(filtered, n)
				}
			}
			nodes = filtered
			keptConns := conns[:0]
			for _, c := range conns {
				if bridgeConnectionTouches(c, targetID) {
					continue
				}
				keptConns = append(keptConns, c)
			}
			conns = keptConns
			applied++
		default:
			return nil, kernel.BadAuthRequest("不支持的画布操作类型: " + opType)
		}
	}
	payload["id"] = row.ID
	payload["nodes"] = nodes
	payload["connections"] = conns
	payload["revision"] = row.Revision
	payload["expectedRevision"] = row.Revision
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	summary, err := s.UpsertUserCanvasProject(device.UserID, raw)
	if err != nil {
		return nil, err
	}
	updated, _ := s.repo.CanvasProjectForUser(device.UserID, row.ID)
	var newRev int64
	if updated != nil {
		newRev = updated.Revision
	}
	return map[string]any{
		"canvasId": row.ID,
		"applied":  applied,
		"revision": newRev,
		"summary":  summary,
	}, nil
}

func (s *Service) BridgeMCPListAssets(device *model.BridgeDevice, limit int) ([]map[string]any, error) {
	if err := s.requireLocalBridgeEnabled(); err != nil {
		return nil, err
	}
	if device == nil || device.Status != "active" {
		return nil, kernel.Unauthorized("设备未授权")
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	assets, err := s.repo.AssetSummaries(device.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, min(len(assets), limit))
	for i, a := range assets {
		if i >= limit {
			break
		}
		out = append(out, map[string]any{
			"id":        a.ID,
			"title":     a.Title,
			"kind":      a.Kind,
			"category":  a.Category,
			"status":    a.Status,
			"updatedAt": a.UpdatedAt,
		})
	}
	return out, nil
}

func (s *Service) BridgeMCPGetTask(device *model.BridgeDevice, taskID string) (map[string]any, error) {
	if err := s.requireLocalBridgeEnabled(); err != nil {
		return nil, err
	}
	if device == nil || device.Status != "active" {
		return nil, kernel.Unauthorized("设备未授权")
	}
	task, err := s.repo.TaskForUser(device.UserID, strings.TrimSpace(taskID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.NotFound("任务不存在或无权访问")
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"id":       task.ID,
		"type":     task.Type,
		"status":   task.Status,
		"stage":    task.Stage,
		"progress": task.Progress,
		"error":    task.Error,
	}
	if strings.TrimSpace(task.ResultJSON) != "" {
		var result any
		if json.Unmarshal([]byte(task.ResultJSON), &result) == nil {
			out["result"] = result
		}
	}
	return out, nil
}

func toSliceMap(v any) []map[string]any {
	raw, ok := v.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// computeBridgeNewNodePosition 为未指定坐标的新节点计算防重叠排布位置（支持相对 afterNodeId 向右延展）。
func computeBridgeNewNodePosition(existing []map[string]any, afterNodeID string, seq int) map[string]any {
	if target := strings.TrimSpace(afterNodeID); target != "" {
		for _, n := range existing {
			if stringValue(n["id"]) == target {
				if pos, ok := n["position"].(map[string]any); ok {
					x, _ := pos["x"].(float64)
					y, _ := pos["y"].(float64)
					return map[string]any{"x": x + 380, "y": y}
				}
			}
		}
	}
	if len(existing) == 0 {
		return map[string]any{"x": 120 + (seq%4)*380, "y": 120 + (seq/4)*280}
	}
	maxX, baseY := 120.0, 120.0
	for _, n := range existing {
		if pos, ok := n["position"].(map[string]any); ok {
			x, _ := pos["x"].(float64)
			y, _ := pos["y"].(float64)
			if x >= maxX {
				maxX = x
				baseY = y
			}
		}
	}
	return map[string]any{"x": maxX + 380, "y": baseY}
}
