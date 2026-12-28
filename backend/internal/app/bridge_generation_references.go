package app

import (
	"encoding/json"
	"strings"

	canvasdoc "yingce/backend/internal/canvas/document"
	"yingce/backend/internal/kernel"
)

// 只用调用方提供的标识定位画布节点。文件类型、地址、尺寸等以账号资源库为准。
type BridgeReferenceImage struct {
	NodeID     string `json:"nodeId,omitempty"`
	ID         string `json:"id,omitempty"`
	AssetID    string `json:"assetId,omitempty"`
	StorageKey string `json:"storageKey,omitempty"`
	ResourceID string `json:"resourceId,omitempty"`
}

// 旧版 CLI 只能从 --options 传引用，不能把这些字段当模型参数参与匹配。
func (req *BridgeGenerationRequest) generationOptions(mode string) (map[string]any, error) {
	options := make(map[string]any, len(req.Options))
	for key, value := range req.Options {
		switch key {
		case "referenceNodeIds", "referenceImages":
			if req.ReferenceNodeIDs != nil || req.ReferenceImages != nil {
				return nil, kernel.BadAuthRequest("参考素材只能指定一次")
			}
			raw, err := json.Marshal(value)
			if err != nil || value == nil {
				return nil, kernel.BadAuthRequest("参考素材必须是数组")
			}
			if key == "referenceNodeIds" {
				err = json.Unmarshal(raw, &req.ReferenceNodeIDs)
			} else {
				err = json.Unmarshal(raw, &req.ReferenceImages)
			}
			if err != nil {
				return nil, kernel.BadAuthRequest("参考素材格式不正确：" + key)
			}
		case "capability":
			if value != mode {
				return nil, kernel.BadAuthRequest("capability 与 mode 不一致")
			}
		default:
			name := canonicalModelOptionName(mode, key)
			if mode == "video" && name == "count" && providerConfigOptionValue(value) == "1" {
				continue
			}
			if systemChannelConfigResetKeys[name] || name == "logicalModelId" || name == "operation" || name == "videoEditOperation" || strings.HasPrefix(name, "reference") || (mode == "video" && !isCapabilityOptionFor(mode, name)) {
				return nil, kernel.BadAuthRequest("不支持的生成选项：" + key)
			}
			if _, ok := options[name]; ok {
				return nil, kernel.BadAuthRequest("重复的生成选项：" + name)
			}
			// 系统渠道会把 capabilityOptions 原样合入 providerConfig，其标量字段为字符串。
			if isCapabilityOptionFor(mode, name) && name != ImageOptionLayerCount {
				value = providerConfigOptionValue(value)
			}
			options[name] = value
		}
	}
	if req.ReferenceNodeIDs != nil && req.ReferenceImages != nil {
		return nil, kernel.BadAuthRequest("referenceNodeIds 和 referenceImages 不能同时指定")
	}
	if req.ReferenceNodeIDs != nil && len(req.ReferenceNodeIDs) == 0 || req.ReferenceImages != nil && len(req.ReferenceImages) == 0 {
		return nil, kernel.BadAuthRequest("参考素材列表不能为空")
	}
	return options, nil
}

func (r BridgeReferenceImage) resolve(nodes map[string]map[string]any) (string, error) {
	id, key, asset := strings.TrimSpace(r.NodeID), strings.TrimSpace(r.StorageKey), strings.TrimSpace(r.AssetID)
	if alias := strings.TrimSpace(r.ID); alias != "" {
		if id != "" && id != alias {
			return "", kernel.BadAuthRequest("参考图节点 ID 不一致")
		}
		id = alias
	}
	if resource := strings.TrimSpace(r.ResourceID); resource != "" {
		if key != "" && key != "resource:"+resource {
			return "", kernel.BadAuthRequest("参考图资源标识不一致")
		}
		key = "resource:" + resource
	}
	if id == "" && key == "" && asset == "" {
		return "", kernel.BadAuthRequest("缺少参考图标识")
	}
	var match string
	for nodeID, node := range nodes {
		if id != "" && id != nodeID || node["type"] != "image" {
			continue
		}
		meta, _ := node["metadata"].(map[string]any)
		if key != "" && key != meta["storageKey"] || asset != "" && asset != meta["assetId"] {
			continue
		}
		if match != "" {
			return "", kernel.BadAuthRequest("参考图对应多个节点，请指定 nodeId")
		}
		match = nodeID
	}
	if match == "" {
		return "", kernel.BadAuthRequest("参考图不存在或与画布节点不一致")
	}
	return match, nil
}

// 沿入线顺序读取素材，文本节点可以汇集参考图。到达媒体节点时停止，
// 避免把生成该素材时用过的其他图片也发送给模型。
func bridgeConnectedReferences(target string, nodes map[string]map[string]any, conns []map[string]any) []string {
	inbound := map[string][]string{}
	for _, edge := range conns {
		from, to := canvasdoc.ConnectionEndpoints(edge)
		inbound[to] = append(inbound[to], from)
	}
	seen := map[string]bool{target: true}
	var ids []string
	var visit func(string)
	visit = func(id string) {
		for _, from := range inbound[id] {
			if seen[from] {
				continue
			}
			seen[from] = true
			switch nodes[from]["type"] {
			case "text":
				visit(from)
			case "image", "video", "audio":
				ids = append(ids, from)
			}
		}
	}
	visit(target)
	return ids
}

func (s *Service) bridgeGenerationReferences(userID string, req BridgeGenerationRequest, list, conns []map[string]any) (map[string]any, error) {
	nodes := make(map[string]map[string]any, len(list))
	for _, node := range list {
		nodes[stringValue(node["id"])] = node
	}
	target := strings.TrimSpace(req.NodeID)
	ids := req.ReferenceNodeIDs
	for _, r := range req.ReferenceImages {
		id, err := r.resolve(nodes)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if ids == nil && target != "" {
		ids = bridgeConnectedReferences(target, nodes, conns)
	}
	refs := map[string]any{}
	seen := map[string]bool{}
	assetKeys := map[string]string{}
	var assets []string
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		node := nodes[id]
		if id == "" || node == nil || id == target || seen[id] {
			return nil, kernel.BadAuthRequest("参考节点不存在、重复或指向目标节点：" + id)
		}
		seen[id] = true
		ref, field, err := cloudAgentReference(s.repo, userID, node)
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(strings.TrimSpace(req.Mode), "image") && field != "referenceImages" {
			return nil, kernel.BadAuthRequest("图片生成仅支持图片参考资产")
		}
		meta, _ := node["metadata"].(map[string]any)
		if assetID := stringValue(meta["assetId"]); assetID != "" {
			key := stringValue(ref["storageKey"])
			if previous, ok := assetKeys[assetID]; ok && previous != key {
				return nil, kernel.BadAuthRequest("参考素材和资源标识不一致")
			}
			assets = append(assets, assetID)
			assetKeys[assetID] = key
			ref["assetId"] = assetID
		}
		items, _ := refs[field].([]any)
		refs[field] = append(items, ref)
	}
	owned, err := s.repo.AssetsForUserIDs(userID, assets)
	if err != nil {
		return nil, err
	}
	for _, asset := range owned {
		if bridgeAssetMatches(asset, assetKeys[asset.ID]) {
			delete(assetKeys, asset.ID)
		}
	}
	if len(assetKeys) > 0 {
		return nil, kernel.BadAuthRequest("参考素材不可用或与画布资源不一致，请重新读取画布")
	}
	return refs, nil
}
