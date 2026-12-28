package cloudapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type ReferenceImage struct {
	NodeID     string `json:"nodeId,omitempty"`
	ID         string `json:"id,omitempty"`
	AssetID    string `json:"assetId,omitempty"`
	StorageKey string `json:"storageKey,omitempty"`
	ResourceID string `json:"resourceId,omitempty"`
}

// CLI 和 MCP 共享请求字段，按用户传入的顺序发送参考素材。
type GenerationRequest struct {
	NodeID           string           `json:"nodeId,omitempty" jsonschema:"已有同类型输出节点 ID，省略则新建"`
	ExpectedRevision int64            `json:"expectedRevision,omitempty" jsonschema:"读取画布时的 revision，避免过期提交"`
	Mode             string           `json:"mode" jsonschema:"生成模式 image 或 video"`
	Model            string           `json:"model" jsonschema:"模型 key、逻辑模型 ID 或模型名"`
	Prompt           string           `json:"prompt" jsonschema:"提示词"`
	Options          map[string]any   `json:"options,omitempty" jsonschema:"模型参数，如 size、quality、count、videoSeconds、vquality"`
	Title            string           `json:"title,omitempty" jsonschema:"自动新建节点时的标题"`
	ReferenceNodeIDs []string         `json:"referenceNodeIds,omitempty" jsonschema:"按提示词中的顺序传入本画布的参考媒体节点 ID，与 referenceImages 二选一"`
	ReferenceImages  []ReferenceImage `json:"referenceImages,omitempty" jsonschema:"按顺序提供画布图片的 nodeId 或 assetId、storageKey 等标识"`
}

func (c *Client) Generate(ctx context.Context, canvasID string, req GenerationRequest) (json.RawMessage, error) {
	canvasID = strings.TrimSpace(canvasID)
	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	req.NodeID, req.Title, req.Model = strings.TrimSpace(req.NodeID), strings.TrimSpace(req.Title), strings.TrimSpace(req.Model)
	if canvasID == "" || req.Model == "" || strings.TrimSpace(req.Prompt) == "" || (req.Mode != "video" && req.Mode != "image") || req.ExpectedRevision < 0 {
		return nil, fmt.Errorf("请检查画布、模型、提示词、生成模式和版本号")
	}
	if req.ReferenceImages != nil && req.ReferenceNodeIDs != nil {
		return nil, fmt.Errorf("referenceImages 和 referenceNodeIds 不能同时指定")
	}
	if req.ReferenceImages != nil && len(req.ReferenceImages) == 0 || req.ReferenceNodeIDs != nil && len(req.ReferenceNodeIDs) == 0 {
		return nil, fmt.Errorf("参考素材列表不能为空")
	}
	return c.DoRaw(ctx, http.MethodPost, "/canvases/"+url.PathEscape(canvasID)+"/generate", req)
}
