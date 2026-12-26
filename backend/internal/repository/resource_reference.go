package repository

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrAssetBusinessReferenced 表示素材仍被项目、镜头或候选等业务引用。
var ErrAssetBusinessReferenced = errors.New("素材仍被业务记录引用")

// AssetBusinessReferenceError 携带事务内复查到的业务引用来源，供上层生成可读提示。
type AssetBusinessReferenceError struct {
	References []ResourceDirectReference
}

func (e *AssetBusinessReferenceError) Error() string { return ErrAssetBusinessReferenced.Error() }
func (e *AssetBusinessReferenceError) Unwrap() error { return ErrAssetBusinessReferenced }

// ResourceReferenceDocument 是资源删除校验使用的只读业务文档快照。
// repository 只按用户范围读取记录；JSON 中的资源引用合同由 service 统一解释。
type ResourceReferenceDocument struct {
	Kind          string
	ID            string
	Title         string
	PrimaryJSON   string
	SecondaryJSON string
	TaskStatus    model.TaskStatus
}

type ResourceDirectReference struct {
	Kind       string
	ID         string
	Title      string
	ResourceID string
	// TaskStatus / TaskResourceRole 供上游 v1.9.2 task_resource_references.go 做删除守卫；
	// 本地基于 ResourceReferenceDocument.TaskStatus 的团队素材判定逻辑保持不变。
	TaskStatus       model.TaskStatus
	TaskResourceRole string
}

type ResourceReferenceSnapshot struct {
	Documents []ResourceReferenceDocument
	Direct    []ResourceDirectReference
}

// AssetVersionsForAssets 按素材 ID 批量读取版本记录。
// 上游画布资产守卫需要单独取版本列表，本地资源引用路径复用它，保持单一实现。
func (r *Repository) AssetVersionsForAssets(assetIDs []string) ([]model.AssetVersion, error) {
	var versions []model.AssetVersion
	err := r.db.Where("asset_id IN ?", assetIDs).Find(&versions).Error
	return versions, err
}

func (r *Repository) AssetResourceRecords(assetID string) ([]model.AssetVersion, []model.AssetRepresentation, error) {
	return r.AssetsResourceRecords([]string{assetID})
}

func (r *Repository) AssetsResourceRecords(assetIDs []string) ([]model.AssetVersion, []model.AssetRepresentation, error) {
	versions, err := r.AssetVersionsForAssets(assetIDs)
	if err != nil {
		return nil, nil, err
	}
	if len(versions) == 0 {
		return versions, nil, nil
	}
	versionIDs := make([]string, 0, len(versions))
	for _, version := range versions {
		versionIDs = append(versionIDs, version.ID)
	}
	var representations []model.AssetRepresentation
	if err := r.db.Where("asset_version_id IN ?", versionIDs).Find(&representations).Error; err != nil {
		return nil, nil, err
	}
	return versions, representations, nil
}

// OtherAssetResourceReferences 只查询整批删除范围之外的素材，不扫描任务和画布。
func (r *Repository) OtherAssetResourceReferences(userID string, excludedAssetIDs []string) (ResourceReferenceSnapshot, error) {
	snapshot := ResourceReferenceSnapshot{}
	var assets []model.Asset
	if err := r.db.Where("user_id = ? AND id NOT IN ?", userID, excludedAssetIDs).Find(&assets).Error; err != nil {
		return snapshot, err
	}
	ids := make([]string, 0, len(assets))
	for _, asset := range assets {
		ids = append(ids, asset.ID)
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: asset.ID, PrimaryJSON: asset.PayloadJSON})
	}
	if len(ids) == 0 {
		return snapshot, nil
	}
	versions, representations, err := r.AssetsResourceRecords(ids)
	if err != nil {
		return snapshot, err
	}
	for _, version := range versions {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: version.ID, PrimaryJSON: version.DefinitionJSON})
	}
	for _, representation := range representations {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: representation.ID, ResourceID: representation.ResourceID})
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: representation.ID, PrimaryJSON: representation.MetadataJSON})
	}
	return snapshot, nil
}

func (r *Repository) ResourcesForUserIDs(userID string, resourceIDs []string) ([]model.Resource, error) {
	if len(resourceIDs) == 0 {
		return []model.Resource{}, nil
	}
	var resources []model.Resource
	err := r.db.Where("user_id = ? AND id IN ?", userID, resourceIDs).Find(&resources).Error
	return resources, err
}

func (r *Repository) ResourcesByIDs(resourceIDs []string) ([]model.Resource, error) {
	if len(resourceIDs) == 0 {
		return []model.Resource{}, nil
	}
	var resources []model.Resource
	err := r.db.Where("id IN ?", resourceIDs).Find(&resources).Error
	return resources, err
}

// ResourceStorageReferenceCount 返回未包含在 excludedResourceIDs 中、但指向同一物理对象的资源记录数。
// 这用于兼容历史数据中多个 Resource 行复用一个对象路径的情况。
func (r *Repository) ResourceStorageReferenceCount(resource *model.Resource, excludedResourceIDs []string) (int64, error) {
	if resource == nil {
		return 0, nil
	}
	query := r.db.Model(&model.Resource{}).
		Where("endpoint = ? AND bucket = ? AND object_key = ?", resource.Endpoint, resource.Bucket, resource.ObjectKey)
	if strings.TrimSpace(resource.Provider) == "" || strings.EqualFold(strings.TrimSpace(resource.Provider), "local") {
		query = query.Where("provider IN ?", []string{"", "local"})
	} else {
		query = query.Where("provider = ?", resource.Provider)
	}
	if len(excludedResourceIDs) > 0 {
		query = query.Where("id NOT IN ?", excludedResourceIDs)
	}
	var count int64
	err := query.Count(&count).Error
	return count, err
}

func (r *Repository) ResourceReferenceSnapshot(userID string, excludingAssetID string, resourceIDs []string) (ResourceReferenceSnapshot, error) {
	return r.ResourceReferenceSnapshotExcludingAssets(userID, []string{excludingAssetID}, resourceIDs)
}

func (r *Repository) ResourceReferenceSnapshotExcludingAssets(userID string, excludingAssetIDs []string, resourceIDs []string) (ResourceReferenceSnapshot, error) {
	snapshot := ResourceReferenceSnapshot{Documents: []ResourceReferenceDocument{}, Direct: []ResourceDirectReference{}}
	_, team := model.TeamIDFromContentKey(userID)
	if len(resourceIDs) == 0 && (!team || len(excludingAssetIDs) == 0) {
		return snapshot, nil
	}
	history, err := r.CanvasHistoryResourceReferences(resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, history...)
	var links []model.CreationConversationResource
	if err := r.db.Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&links).Error; err != nil {
		return snapshot, err
	}
	for _, link := range links {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "创作对话", ID: link.ConversationID, Title: "创作历史中的媒体", ResourceID: link.ResourceID})
	}
	dramaReferences, err := r.DramaResourceReferences(userID, resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, dramaReferences...)
	logReferences, err := r.APICallLogResourceReferences(userID, resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, logReferences...)
	var leases []model.CloudAgentResourceLease
	if err := r.db.Where("user_id = ? AND resource_id IN ? AND expires_at > ?", userID, resourceIDs, time.Now()).Find(&leases).Error; err != nil {
		return snapshot, err
	}
	for _, lease := range leases {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "Agent 待执行引用", ID: lease.OwnerID, Title: "已准备的生成输入", ResourceID: lease.ResourceID})
	}

	var batchVideoReferences []model.BatchVideoReferenceAsset
	if err := r.db.Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&batchVideoReferences).Error; err != nil {
		return snapshot, err
	}
	for _, reference := range batchVideoReferences {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "批量视频参考素材", ID: reference.ID, Title: reference.Title, ResourceID: reference.ResourceID})
	}
	var materialBatches []model.BatchVideoMaterialBatch
	if err := r.db.Where("user_id = ?", userID).Find(&materialBatches).Error; err != nil {
		return snapshot, err
	}
	for _, batch := range materialBatches {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "批量视频素材批次", ID: batch.ID, Title: batch.Label, PrimaryJSON: batch.MaterialJSON})
	}

	var toolRecords []model.Tool
	if err := r.db.Where("owner_id = ?", userID).Find(&toolRecords).Error; err != nil {
		return snapshot, err
	}
	for _, tool := range toolRecords {
		var extra []string
		if tool.ExtraInfoJSON != "" {
			if err := json.Unmarshal([]byte(tool.ExtraInfoJSON), &extra); err != nil {
				return snapshot, err
			}
		}
		payload, err := json.Marshal(map[string]any{"coverUrl": tool.Cover, "url": tool.MediaURL, "referenceUrls": extra})
		if err != nil {
			return snapshot, err
		}
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "工具", ID: strconv.FormatInt(tool.ID, 10), Title: tool.Label, PrimaryJSON: string(payload)})
	}
	var workbenchTools []model.WorkbenchTool
	if err := r.db.Where("(icon_resource_id IN ? OR cover_resource_id IN ?) AND enabled = ?", resourceIDs, resourceIDs, true).Find(&workbenchTools).Error; err != nil {
		return snapshot, err
	}
	for _, tool := range workbenchTools {
		if tool.IconResourceID != "" && slices.Contains(resourceIDs, tool.IconResourceID) {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "工作台工具图标", ID: tool.ID, Title: tool.Name, ResourceID: tool.IconResourceID})
		}
		if tool.CoverResourceID != "" && slices.Contains(resourceIDs, tool.CoverResourceID) {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "工作台工具封面", ID: tool.ID, Title: tool.Name, ResourceID: tool.CoverResourceID})
		}
	}

	var assets []model.Asset
	assetQuery := r.db.Where("user_id = ?", userID)
	if len(excludingAssetIDs) > 0 {
		assetQuery = assetQuery.Where("id NOT IN ?", excludingAssetIDs)
	}
	if err := assetQuery.Find(&assets).Error; err != nil {
		return snapshot, err
	}
	for _, asset := range assets {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: asset.ID, Title: asset.Title, PrimaryJSON: asset.PayloadJSON})
	}

	var canvases []model.CanvasProject
	if err := r.db.Where("user_id = ?", userID).Find(&canvases).Error; err != nil {
		return snapshot, err
	}
	for _, canvas := range canvases {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "画布", ID: canvas.ID, Title: canvas.Title, PrimaryJSON: canvas.PayloadJSON})
	}
	// 团队空间：画布历史快照与创作对话里也可能引用素材，删除前必须一并检查，
	// 否则会误删被历史版本引用的素材（上游团队权限校验逻辑）。
	if team && len(excludingAssetIDs) != 0 {
		var snapshots []model.CanvasSnapshot
		if err := r.db.Select("id, title, payload_json").Where("user_id = ? AND payload_json LIKE ?", userID, `%"assetId"%`).Find(&snapshots).Error; err != nil {
			return snapshot, err
		}
		for _, row := range snapshots {
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "画布历史", ID: row.ID, Title: row.Title, PrimaryJSON: row.PayloadJSON})
		}
		var messages []ResourceReferenceDocument
		err := r.db.Table("creation_conversation_messages AS m").Select("m.conversation_id AS id, c.title, m.payload_json AS primary_json").
			Joins("JOIN creation_conversations AS c ON c.user_id = m.user_id AND c.id = m.conversation_id").
			Where("m.user_id = ? AND c.deleted = ? AND m.deleted = ? AND m.payload_json LIKE ?", userID, false, false, `%"assetId"%`).Scan(&messages).Error
		if err != nil {
			return snapshot, err
		}
		for _, message := range messages {
			message.Kind = "创作对话"
			snapshot.Documents = append(snapshot.Documents, message)
		}
	}

	tasks, err := r.referenceTasks(userID, resourceIDs)
	if err != nil {
		return snapshot, err
	}
	// 团队素材删除时，任务可能只记录 assetId，不记录 resourceID。
	// 这类引用必须按素材 ID 扫描出来，再交给 app 层做内容级判定。
	if team && len(excludingAssetIDs) > 0 {
		assetTasks, assetErr := r.referenceTasksByAssetIDs(userID, excludingAssetIDs)
		if assetErr != nil {
			return snapshot, assetErr
		}
		tasks = mergeResourceReferenceTasks(tasks, assetTasks)
	}
	taskStatuses := make(map[string]model.TaskStatus, len(tasks))
	for _, task := range tasks {
		taskStatuses[task.ID] = task.Status
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务", ID: task.ID, Title: task.Prompt, PrimaryJSON: task.InputJSON, SecondaryJSON: task.ResultJSON, TaskStatus: task.Status})
	}

	var runs []model.CreationRun
	if err := r.db.Where("user_id = ?", userID).Find(&runs).Error; err != nil {
		return snapshot, err
	}
	for _, run := range runs {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "创作会话", ID: run.ID, Title: "智能创作", PrimaryJSON: run.StateJSON, SecondaryJSON: run.ApprovedOperationsJSON})
	}
	var submissions []model.CreationSubmission
	if err := r.db.Where("user_id = ? AND revoked_at IS NULL", userID).Find(&submissions).Error; err != nil {
		return snapshot, err
	}
	for _, submission := range submissions {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "创作执行项", ID: submission.ID, Title: submission.ItemKey, PrimaryJSON: submission.RequestJSON})
	}

	taskLogs, err := r.referenceTaskLogs(userID, resourceIDs)
	if err != nil {
		return snapshot, err
	}
	if team && len(excludingAssetIDs) > 0 {
		assetLogs, assetErr := r.referenceTaskLogsByAssetIDs(userID, excludingAssetIDs)
		if assetErr != nil {
			return snapshot, assetErr
		}
		taskLogs = mergeResourceReferenceTaskLogs(taskLogs, assetLogs)
	}
	for _, taskLog := range taskLogs {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务日志", ID: taskLog.ID, Title: taskLog.Message, PrimaryJSON: taskLog.Payload, TaskStatus: taskStatuses[taskLog.TaskID]})
	}

	// 任务结果在 SQL 中按资源 ID 分批过滤；resourceIDs 为空时跳过，避免读取用户全部结果。
	for start := 0; start < len(resourceIDs); start += resourceReferenceQueryChunk {
		chunk := resourceIDs[start:min(start+resourceReferenceQueryChunk, len(resourceIDs))]
		conditions := make([]string, 0, len(chunk)*2)
		args := make([]interface{}, 0, len(chunk)*2)
		for _, resourceID := range chunk {
			pattern := "%" + resourceID + "%"
			conditions = append(conditions, "url LIKE ? OR payload LIKE ?")
			args = append(args, pattern, pattern)
		}
		var results []model.Result
		if err := r.db.Select("id", "task_id", "kind", "url", "payload").
			Where("user_id = ?", userID).
			Where("("+strings.Join(conditions, " OR ")+")", args...).
			Find(&results).Error; err != nil {
			return snapshot, err
		}
		for _, result := range results {
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务结果", ID: result.ID, Title: result.Kind, PrimaryJSON: result.URL, SecondaryJSON: result.Payload, TaskStatus: taskStatuses[result.TaskID]})
		}
	}

	var projects []model.Project
	if err := r.db.Where("user_id = ?", userID).Find(&projects).Error; err != nil {
		return snapshot, err
	}
	for _, project := range projects {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "项目", ID: project.ID, Title: project.Name, PrimaryJSON: project.StyleProfileJSON})
		if project.CoverResourceID != "" && slices.Contains(resourceIDs, project.CoverResourceID) {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "项目主图", ID: project.ID, Title: project.Name, ResourceID: project.CoverResourceID})
		}
	}

	var ecommerceProjects []model.EcommerceProject
	if err := r.db.Where("user_id = ?", userID).Find(&ecommerceProjects).Error; err != nil {
		return snapshot, err
	}
	for _, project := range ecommerceProjects {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商项目", ID: project.ID, Title: project.Name, PrimaryJSON: project.DraftJSON, SecondaryJSON: project.PlanJSON})
	}
	var styles []model.StyleProfile
	if err := r.db.Where("user_id = ?", userID).Find(&styles).Error; err != nil {
		return snapshot, err
	}
	for _, style := range styles {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "风格", ID: style.ID, Title: style.Name, PrimaryJSON: style.CoverURL, SecondaryJSON: style.ProfileJSON})
	}

	type joinedDocument struct {
		ID            string
		Title         string
		PrimaryJSON   string
		SecondaryJSON string
	}
	var versions []joinedDocument
	versionQuery := r.db.Table("asset_versions").
		Select("asset_versions.id, assets.title, asset_versions.definition_json AS primary_json").
		Joins("JOIN assets ON assets.id = asset_versions.asset_id").
		Where("assets.user_id = ?", userID)
	if len(excludingAssetIDs) > 0 {
		versionQuery = versionQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
	}
	if err := versionQuery.Scan(&versions).Error; err != nil {
		return snapshot, err
	}
	for _, version := range versions {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: version.ID, Title: version.Title, PrimaryJSON: version.PrimaryJSON})
	}

	var candidates []joinedDocument
	candidateQuery := r.db.Table("project_asset_candidates").
		Select("project_asset_candidates.id, projects.name AS title, project_asset_candidates.details_json AS primary_json").
		Joins("JOIN projects ON projects.id = project_asset_candidates.project_id").
		Where("projects.user_id = ?", userID)
	if err := candidateQuery.Scan(&candidates).Error; err != nil {
		return snapshot, err
	}
	for _, candidate := range candidates {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "项目", ID: candidate.ID, Title: candidate.Title, PrimaryJSON: candidate.PrimaryJSON})
	}

	var steps []joinedDocument
	stepQuery := r.db.Table("workflow_step_instances").
		Select("workflow_step_instances.id, workflow_step_instances.name AS title, workflow_step_instances.input_json AS primary_json, workflow_step_instances.output_json AS secondary_json").
		Joins("JOIN workflow_instances ON workflow_instances.id = workflow_step_instances.workflow_instance_id").
		Joins("JOIN projects ON projects.id = workflow_instances.project_id").
		Where("projects.user_id = ?", userID)
	if err := stepQuery.Scan(&steps).Error; err != nil {
		return snapshot, err
	}
	for _, step := range steps {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "工作流", ID: step.ID, Title: step.Title, PrimaryJSON: step.PrimaryJSON, SecondaryJSON: step.SecondaryJSON})
	}

	var shotArtifacts []joinedDocument
	artifactDocumentQuery := r.db.Table("shot_artifacts").
		Select("shot_artifacts.id, shots.title, shot_artifacts.metadata_json AS primary_json").
		Joins("JOIN shots ON shots.id = shot_artifacts.shot_id").
		Joins("JOIN projects ON projects.id = shots.project_id").
		Where("projects.user_id = ?", userID)
	if err := artifactDocumentQuery.Scan(&shotArtifacts).Error; err != nil {
		return snapshot, err
	}
	for _, artifact := range shotArtifacts {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "镜头产物", ID: artifact.ID, Title: artifact.Title, PrimaryJSON: artifact.PrimaryJSON})
	}

	type joinedRepresentation struct {
		ID           string
		Title        string
		ResourceID   string
		MetadataJSON string
	}
	var representations []joinedRepresentation
	representationQuery := r.db.Table("asset_representations").
		Select("asset_representations.id, assets.title, asset_representations.resource_id, asset_representations.metadata_json").
		Joins("JOIN asset_versions ON asset_versions.id = asset_representations.asset_version_id").
		Joins("JOIN assets ON assets.id = asset_versions.asset_id").
		Where("assets.user_id = ?", userID)
	if len(excludingAssetIDs) > 0 {
		representationQuery = representationQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
	}
	if err := representationQuery.Scan(&representations).Error; err != nil {
		return snapshot, err
	}
	for _, representation := range representations {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: representation.ID, Title: representation.Title, ResourceID: representation.ResourceID})
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: representation.ID, Title: representation.Title, PrimaryJSON: representation.MetadataJSON})
	}

	var voices []model.VoiceProfile
	if err := r.db.Where("user_id = ? AND sample_resource_id IN ?", userID, resourceIDs).Find(&voices).Error; err != nil {
		return snapshot, err
	}
	for _, voice := range voices {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "声音", ID: voice.ID, Title: voice.Name, ResourceID: voice.SampleResourceID})
	}

	type joinedShotArtifact struct {
		ID         string
		Title      string
		ResourceID string
	}
	var artifacts []joinedShotArtifact
	if err := r.db.Table("shot_artifacts").
		Select("shot_artifacts.id, shots.title, shot_artifacts.resource_id").
		Joins("JOIN shots ON shots.id = shot_artifacts.shot_id").
		Joins("JOIN projects ON projects.id = shots.project_id").
		Where("projects.user_id = ? AND shot_artifacts.resource_id IN ?", userID, resourceIDs).
		Scan(&artifacts).Error; err != nil {
		return snapshot, err
	}
	for _, artifact := range artifacts {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "镜头产物", ID: artifact.ID, Title: artifact.Title, ResourceID: artifact.ResourceID})
	}

	var announcements []model.Announcement
	if err := r.db.Where("created_by = ? AND image_resource_id IN ?", userID, resourceIDs).Find(&announcements).Error; err != nil {
		return snapshot, err
	}
	for _, announcement := range announcements {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "公告", ID: announcement.ID, Title: announcement.Title, ResourceID: announcement.ImageResourceID})
	}

	var announcementDrafts []model.AnnouncementImageDraft
	if err := r.db.Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&announcementDrafts).Error; err != nil {
		return snapshot, err
	}
	for _, draft := range announcementDrafts {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "公告草稿", ID: draft.ResourceID, ResourceID: draft.ResourceID})
	}

	// 反馈附件只记录在 user_feedbacks.attachments 中，不进入素材或画布；漏掉会被孤儿清理删除，后台收件箱无法查看。
	var feedbacks []model.UserFeedback
	if err := r.db.Select("id", "title", "attachments").Where("user_id = ? AND attachments <> ? AND attachments <> ?", userID, "", "[]").Find(&feedbacks).Error; err != nil {
		return snapshot, err
	}
	for _, feedback := range feedbacks {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: FeedbackResourceReferenceKind, ID: feedback.ID, Title: feedback.Title, PrimaryJSON: feedback.Attachments})
	}
	return snapshot, nil
}

const resourceReferenceQueryChunk = 100

// referenceTasks 按资源分块查询任务，避免资源数超过 100 时退化为全量任务扫描。
func (r *Repository) referenceTasks(userID string, resourceIDs []string) ([]model.Task, error) {
	found := map[string]model.Task{}
	for start := 0; start < len(resourceIDs); start += resourceReferenceQueryChunk {
		end := start + resourceReferenceQueryChunk
		if end > len(resourceIDs) {
			end = len(resourceIDs)
		}
		conditions := make([]string, 0, end-start)
		args := make([]interface{}, 0, (end-start)*2)
		for _, resourceID := range resourceIDs[start:end] {
			conditions = append(conditions, "input_json LIKE ? OR result_json LIKE ?")
			args = append(args, "%"+resourceID+"%", "%"+resourceID+"%")
		}
		var tasks []model.Task
		if err := r.db.Select("id", "prompt", "status", "input_json", "result_json").
			Where("user_id = ?", userID).
			Where(strings.Join(conditions, " OR "), args...).
			Find(&tasks).Error; err != nil {
			return nil, err
		}
		for _, task := range tasks {
			found[task.ID] = task
		}
	}
	tasks := make([]model.Task, 0, len(found))
	for _, task := range found {
		tasks = append(tasks, task)
	}
	slices.SortFunc(tasks, func(left, right model.Task) int { return strings.Compare(left.ID, right.ID) })
	return tasks, nil
}

// referenceTaskLogs 与 referenceTasks 使用同样的分块策略，避免大项目删除时读全量日志。
func (r *Repository) referenceTaskLogs(userID string, resourceIDs []string) ([]model.TaskLog, error) {
	found := map[string]model.TaskLog{}
	for start := 0; start < len(resourceIDs); start += resourceReferenceQueryChunk {
		end := start + resourceReferenceQueryChunk
		if end > len(resourceIDs) {
			end = len(resourceIDs)
		}
		conditions := make([]string, 0, end-start)
		args := make([]interface{}, 0, end-start)
		for _, resourceID := range resourceIDs[start:end] {
			conditions = append(conditions, "payload LIKE ?")
			args = append(args, "%"+resourceID+"%")
		}
		var logs []model.TaskLog
		if err := r.db.Select("id", "task_id", "message", "payload").
			Where("user_id = ?", userID).
			Where(strings.Join(conditions, " OR "), args...).
			Find(&logs).Error; err != nil {
			return nil, err
		}
		for _, log := range logs {
			found[log.ID] = log
		}
	}
	logs := make([]model.TaskLog, 0, len(found))
	for _, log := range found {
		logs = append(logs, log)
	}
	slices.SortFunc(logs, func(left, right model.TaskLog) int { return strings.Compare(left.ID, right.ID) })
	return logs, nil
}

func (r *Repository) AssetBusinessReferences(userID string, assetID string) ([]ResourceDirectReference, error) {
	type projectReference struct {
		ID    string
		Title string
	}
	var projects []projectReference
	if err := r.db.Table("project_asset_links").
		Distinct("projects.id, projects.name AS title").
		Joins("JOIN projects ON projects.id = project_asset_links.project_id").
		Where("projects.user_id = ? AND project_asset_links.asset_id = ?", userID, assetID).
		Scan(&projects).Error; err != nil {
		return nil, err
	}
	var shotProjects []projectReference
	if err := r.db.Table("shot_asset_references").
		Distinct("projects.id, projects.name AS title").
		Joins("JOIN asset_versions ON asset_versions.id = shot_asset_references.asset_version_id").
		Joins("JOIN shots ON shots.id = shot_asset_references.shot_id").
		Joins("JOIN projects ON projects.id = shots.project_id").
		Where("projects.user_id = ? AND asset_versions.asset_id = ?", userID, assetID).
		Scan(&shotProjects).Error; err != nil {
		return nil, err
	}
	var candidateProjects []projectReference
	if err := r.db.Table("project_asset_candidates").
		Distinct("projects.id, projects.name AS title").
		Joins("JOIN projects ON projects.id = project_asset_candidates.project_id").
		Where("projects.user_id = ? AND project_asset_candidates.resolved_asset_id = ?", userID, assetID).
		Scan(&candidateProjects).Error; err != nil {
		return nil, err
	}
	result := make([]ResourceDirectReference, 0, len(projects)+len(shotProjects)+len(candidateProjects))
	for _, project := range append(append(projects, shotProjects...), candidateProjects...) {
		result = append(result, ResourceDirectReference{Kind: "项目", ID: project.ID, Title: project.Title})
	}
	return result, nil
}

func (r *Repository) DeleteAssetAndResources(userID string, assetID string, resourceIDs []string, deletionJobs []model.ResourceDeletionJob, deleteReferencedResources bool) error {
	return r.DeleteAssetsAndResources(userID, []string{assetID}, resourceIDs, deletionJobs, deleteReferencedResources)
}

func (r *Repository) referenceTasksByAssetIDs(userID string, assetIDs []string) ([]model.Task, error) {
	if len(assetIDs) == 0 {
		return nil, nil
	}
	var tasks []model.Task
	if err := r.db.Select("id", "prompt", "status", "input_json", "result_json").
		Where("user_id = ?", userID).
		Where("input_json LIKE ? OR result_json LIKE ?", `%"assetId"%`, `%"assetId"%`).
		Find(&tasks).Error; err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(assetIDs))
	for _, id := range assetIDs {
		if id != "" {
			wanted[id] = struct{}{}
		}
	}
	result := make([]model.Task, 0, len(tasks))
	for _, task := range tasks {
		if documentReferencesAssetID(task.InputJSON, wanted) || documentReferencesAssetID(task.ResultJSON, wanted) {
			result = append(result, task)
		}
	}
	return result, nil
}

func (r *Repository) referenceTaskLogsByAssetIDs(userID string, assetIDs []string) ([]model.TaskLog, error) {
	if len(assetIDs) == 0 {
		return nil, nil
	}
	var logs []model.TaskLog
	if err := r.db.Select("id", "task_id", "message", "payload").
		Where("user_id = ?", userID).
		Where("payload LIKE ?", `%"assetId"%`).
		Find(&logs).Error; err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(assetIDs))
	for _, id := range assetIDs {
		if id != "" {
			wanted[id] = struct{}{}
		}
	}
	result := make([]model.TaskLog, 0, len(logs))
	for _, log := range logs {
		if documentReferencesAssetID(log.Payload, wanted) {
			result = append(result, log)
		}
	}
	return result, nil
}

func documentReferencesAssetID(raw string, ids map[string]struct{}) bool {
	if len(ids) == 0 || !strings.Contains(raw, `"assetId"`) {
		return false
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return false
	}
	var visit func(any) bool
	visit = func(item any) bool {
		switch typed := item.(type) {
		case []any:
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		case map[string]any:
			if id, ok := typed["assetId"].(string); ok {
				if _, found := ids[id]; found {
					return true
				}
			}
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}

func mergeResourceReferenceTasks(base, extra []model.Task) []model.Task {
	seen := make(map[string]struct{}, len(base)+len(extra))
	result := make([]model.Task, 0, len(base)+len(extra))
	for _, task := range append(base, extra...) {
		if _, exists := seen[task.ID]; exists {
			continue
		}
		seen[task.ID] = struct{}{}
		result = append(result, task)
	}
	slices.SortFunc(result, func(left, right model.Task) int { return strings.Compare(left.ID, right.ID) })
	return result
}

func mergeResourceReferenceTaskLogs(base, extra []model.TaskLog) []model.TaskLog {
	seen := make(map[string]struct{}, len(base)+len(extra))
	result := make([]model.TaskLog, 0, len(base)+len(extra))
	for _, log := range append(base, extra...) {
		if _, exists := seen[log.ID]; exists {
			continue
		}
		seen[log.ID] = struct{}{}
		result = append(result, log)
	}
	slices.SortFunc(result, func(left, right model.TaskLog) int { return strings.Compare(left.ID, right.ID) })
	return result
}

func (r *Repository) DeleteAssetsAndResources(userID string, assetIDs []string, resourceIDs []string, deletionJobs []model.ResourceDeletionJob, deleteReferencedResources bool) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		logReferences, err := New(tx).APICallLogResourceReferences(userID, resourceIDs)
		if err != nil {
			return err
		}
		if len(logReferences) > 0 {
			return ErrAdminResourceStillReferenced
		}
		var ownedAssets []model.Asset
		query := tx.Where("user_id = ? AND id IN ?", userID, assetIDs).Order("id")
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.Find(&ownedAssets).Error; err != nil {
			return err
		}
		if len(assetIDs) == 0 || len(ownedAssets) != len(assetIDs) {
			return gorm.ErrRecordNotFound
		}
		if deleteReferencedResources {
			// 彻底删除：移除被删资源的画布历史索引，让删除 worker 可以释放物理对象；
			// 历史快照正文保留，恢复该版本时由画布断链修复处理失效媒体。
			if len(resourceIDs) > 0 {
				// 与历史快照写入串行化，避免清除索引后又插入外键引用。
				if r.Dialect() == "postgres" {
					var resources []model.Resource
					if err := tx.Select("id").Where("id IN ?", resourceIDs).Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&resources).Error; err != nil {
						return err
					}
				}
				if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.CanvasSnapshotResource{}).Error; err != nil {
					return err
				}
			}
		} else {
			if r.Dialect() == "postgres" && len(resourceIDs) > 0 {
				var lockedResources []model.Resource
				if err := tx.Select("id").Where("id IN ?", resourceIDs).Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&lockedResources).Error; err != nil {
					return err
				}
			}
			if err := New(tx).RequireNoCanvasHistoryReferences(resourceIDs); err != nil {
				// 受保护删除不得让任何画布历史快照失效。
				return err
			}
			references, err := New(tx).taskResourceReferences(userID, resourceIDs)
			if err != nil {
				return err
			}
			for _, reference := range references {
				if reference.BlocksAssetDelete() {
					return ErrResourceCleanupStillReferenced
				}
			}
		}
		versionIDs := tx.Model(&model.AssetVersion{}).Select("id").Where("asset_id IN ?", assetIDs)
		if err := tx.Where("asset_version_id IN (?)", versionIDs).Delete(&model.ShotAssetReference{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_version_id IN (?)", versionIDs).Delete(&model.CharacterVoiceBinding{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_version_id IN (?)", versionIDs).Delete(&model.AssetRepresentation{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_id IN ?", assetIDs).Delete(&model.ProjectAssetLink{}).Error; err != nil {
			return err
		}
		if err := tx.Where("resolved_asset_id IN ?", assetIDs).Delete(&model.ProjectAssetCandidate{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_id IN ?", assetIDs).Delete(&model.AssetVersion{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.Asset{}, "id IN ? AND user_id = ?", assetIDs, userID).Error; err != nil {
			return err
		}
		if len(deletionJobs) > 0 {
			if err := tx.Create(&deletionJobs).Error; err != nil {
				return err
			}
		}
		if len(resourceIDs) == 0 {
			return nil
		}
		if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.ArkPrivateAssetBinding{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ? AND id IN ?", userID, resourceIDs).Delete(&model.Resource{}).Error
	})
}
