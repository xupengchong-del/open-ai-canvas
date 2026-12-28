package app

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
)

func bridgeVideoFixture(t *testing.T) (*Service, *gorm.DB, *model.BridgeDevice, string, BridgeGenerationRequest) {
	t.Helper()
	s, db, a := agentMediaFixture(t)
	dev, id := bridgeFourImageCanvas(t, s, db)
	return s, db, dev, id, BridgeGenerationRequest{Mode: a.Mode, Model: a.ChannelModelKey, Prompt: a.Prompt, Options: map[string]any{"videoSeconds": 15, "vquality": "720p"}}
}

func bridgeTestCanvas(t *testing.T, s *Service) (*model.BridgeDevice, string) {
	t.Helper()
	features := platform.DefaultFeatureAvailability()
	features.LocalBridgeEnabled = true
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	if _, err := s.UpdateFeatureAvailability(admin, features); err != nil {
		t.Fatal(err)
	}
	dev := pairTestBridgeDevice(t, s, "user")
	created, err := s.BridgeCreateCanvas(dev, BridgeCreateCanvasRequest{Title: "四图视频"})
	if err != nil {
		t.Fatal(err)
	}
	id := stringValue(created["id"])
	return dev, id
}

func bridgeFourImageCanvas(t *testing.T, s *Service, db *gorm.DB) (*model.BridgeDevice, string) {
	t.Helper()
	dev, id := bridgeTestCanvas(t, s)
	var ops []map[string]any
	for _, node := range []string{"a", "b", "c", "d"} {
		resource := &model.Resource{ID: "source-" + node, UserID: dev.UserID, Kind: "image", Status: "ready", MimeType: "image/png", Width: 640, Height: 480, Size: 50}
		if err := db.Create(resource).Error; err != nil {
			t.Fatal(err)
		}
		ops = append(ops, map[string]any{"type": "add_node", "nodeId": node, "resourceId": resource.ID})
	}
	for _, kind := range []string{"text", "video"} {
		ops = append(ops, map[string]any{"type": "add_node", "nodeId": kind, "nodeType": kind})
	}
	if _, err := s.BridgeMCPApplyCanvasOps(dev, id, BridgeMCPCanvasOpRequest{Ops: ops}); err != nil {
		t.Fatal(err)
	}
	return dev, id
}

func TestBridgeGenerationVideo(t *testing.T) {
	s, _, dev, id, base := bridgeVideoFixture(t)
	check := func(req BridgeGenerationRequest, operation, order string) {
		t.Helper()
		result, err := s.BridgeRunGeneration(dev, id, req)
		if err != nil {
			t.Fatal(err)
		}
		taskID := stringValue(result["task"].(map[string]any)["id"])
		task, err := s.repo.TaskForUser(dev.UserID, taskID)
		if err != nil {
			t.Fatal(err)
		}
		var input map[string]any
		if err := json.Unmarshal([]byte(task.InputJSON), &input); err != nil {
			t.Fatal(err)
		}
		meta := input["metadata"].(map[string]any)
		config := input["config"].(map[string]any)
		if req.Options["videoSeconds"] != nil && (config["videoSeconds"] != "15" || config["vquality"] != "720p") {
			t.Fatalf("video settings = %v %v", config["videoSeconds"], config["vquality"])
		}
		if task.Operation != operation || meta["videoEditOperation"] != operation || meta["nodeId"] != result["nodeId"] || task.Status != model.TaskStatusQueued {
			t.Fatalf("operation=%s meta=%v status=%s", task.Operation, meta, task.Status)
		}
		refs := toSliceMap(input["referenceImages"])
		if len(refs) != len(order) {
			t.Fatalf("want %s, got %d refs", order, len(refs))
		}
		for i, ref := range refs {
			node := string(order[i])
			if ref["id"] != node || ref["storageKey"] != "resource:source-"+node || stringValue(ref["assetId"]) == "" {
				t.Fatalf("ref %d = %v", i, ref)
			}
		}
		row, err := s.repo.CanvasProjectForUser(dev.UserID, id)
		if err != nil || row.Revision != result["revision"] {
			t.Fatalf("task binding missing: %v", err)
		}
		var doc bridgeCanvasDocument
		if err := json.Unmarshal([]byte(row.PayloadJSON), &doc); err != nil {
			t.Fatal(err)
		}
		node := bridgeNodeByID(doc.Nodes, stringValue(result["nodeId"]))
		bound, _ := node["metadata"].(map[string]any)
		if bound["taskId"] != taskID || bound["status"] != "loading" || bound["prompt"] != req.Prompt || (req.NodeID != "" && req.NodeID != node["id"]) {
			t.Fatalf("target %v not bound to task %s", node, taskID)
		}
	}
	req := base
	if err := json.Unmarshal([]byte(`{"capability":"video","referenceNodeIds":["c","b","d","a"]}`), &req); err != nil {
		t.Fatal(err)
	}
	check(req, "reference_to_video", "cbda")
	check(base, "text_to_video", "")
	req = base
	req.Options = map[string]any{"referenceImages": []any{map[string]any{"storageKey": "resource:source-b"}, map[string]any{"nodeId": "c"}}}
	check(req, "reference_to_video", "bc")
	var ops []map[string]any
	for _, from := range []string{"d", "c", "b", "a"} {
		ops = append(ops, map[string]any{"type": "connect_nodes", "from": from, "to": "text"})
	}
	ops = append(ops, map[string]any{"type": "connect_nodes", "from": "text", "to": "video"})
	if _, err := s.BridgeMCPApplyCanvasOps(dev, id, BridgeMCPCanvasOpRequest{Ops: ops}); err != nil {
		t.Fatal(err)
	}
	base.NodeID = "video"
	check(base, "reference_to_video", "dcba")
	if _, err := s.BridgeRunGeneration(dev, id, base); err == nil {
		t.Fatal("queued node submitted twice")
	}
}

func TestBridgeGenerationRejectsInvalidReferencesAndOptions(t *testing.T) {
	s, db, dev, id, req := bridgeVideoFixture(t)
	row, err := s.repo.CanvasProjectForUser(dev.UserID, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, body string }{
		{"stale", `{"expectedRevision":999}`},
		{"negative", `{"expectedRevision":-2}`},
		{"mismatched target", `{"nodeId":"text"}`},
		{"unknown", `{"referenceNodeIds":["a","missing"]}`},
		{"self", `{"nodeId":"video","referenceNodeIds":["video"]}`},
		{"text", `{"referenceNodeIds":["text"]}`},
		{"duplicate", `{"referenceNodeIds":["a"," a "]}`},
		{"foreign", `{"referenceImages":[{"storageKey":"resource:private"}]}`},
		{"wrong asset", `{"referenceImages":[{"nodeId":"a","assetId":"wrong"}]}`},
		{"conflict", `{"referenceImages":[{"id":"a","nodeId":"b"}]}`},
		{"unexpected URL", `{"referenceImages":[{"url":"https://example.invalid"}]}`},
		{"empty", `{"referenceImages":[]}`},
		{"two sources", `{"referenceImages":[{"nodeId":"a"}],"options":{"referenceNodeIds":["b"]}}`},
		{"invalid array", `{"options":{"referenceImages":"a"}}`},
		{"capability", `{"options":{"capability":"image"}}`},
		{"different mode", `{"capability":"image"}`},
		{"channel", `{"options":{"channelId":"other"}}`},
		{"duration twice", `{"options":{"duration":10,"videoSeconds":5}}`},
		{"unsupported duration", `{"options":{"videoSeconds":9999}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := req
			r.Options = nil
			if err := json.Unmarshal([]byte(test.body), &r); err != nil {
				t.Fatal(err)
			}
			_, err := s.BridgeRunGeneration(dev, id, r)
			if err == nil {
				t.Fatal("invalid submission queued")
			}
			if test.name == "unsupported duration" {
				var cause *ModelError
				if !errors.As(err, &cause) || cause.ErrorCode != ErrCodeModelCapabilityNotSupported || !strings.Contains(err.Error(), "时长") {
					t.Fatalf("missing capability reason: %v", err)
				}
			}
		})
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", "source-a").Update("user_id", "other").Error; err != nil {
		t.Fatal(err)
	}
	req.ReferenceNodeIDs = []string{"a"}
	if _, err := s.BridgeRunGeneration(dev, id, req); err == nil {
		t.Fatal("accepted unowned resource")
	}
	after, err := s.repo.CanvasProjectForUser(dev.UserID, id)
	if err != nil || after.Revision != row.Revision {
		t.Fatalf("canvas changed: %v", err)
	}
	assertNoBridgeCharges(t, db, dev)
}

func TestBridgeGenerationImage(t *testing.T) {
	s, _, a := agentPixelImageFixture(t)
	dev, id := bridgeTestCanvas(t, s)
	req := BridgeGenerationRequest{Mode: "image", Prompt: a.Prompt, Model: a.ChannelModelKey, Options: map[string]any{"count": 1, "size": a.Size}}
	result, err := s.BridgeRunGeneration(dev, id, req)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.repo.TaskForUser(dev.UserID, stringValue(result["task"].(map[string]any)["id"]))
	if err != nil || task.Operation != "image" || task.Type != "canvas_image" {
		t.Fatalf("image generation: %v", err)
	}
}

func TestBridgeGenerationConnectionOrder(t *testing.T) {
	nodes := map[string]map[string]any{"text": {"type": "text"}, "a": {"type": "image"}, "b": {"type": "image"}, "old": {"type": "image"}}
	links := []map[string]any{{"source": "b", "target": "video"}, {"from": "text", "to": "video"}, bridgeCanvasConnection("a", "text"), bridgeCanvasConnection("b", "text"), bridgeCanvasConnection("video", "text"), bridgeCanvasConnection("old", "a")}
	if got := bridgeConnectedReferences("video", nodes, links); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("reference order: %v", got)
	}
}

func TestBridgeGenerationRollback(t *testing.T) {
	s, db, dev, id, req := bridgeVideoFixture(t)
	if err := db.Exec("CREATE TRIGGER fail_canvas BEFORE UPDATE ON canvas_projects BEGIN SELECT RAISE(ABORT, 'test canvas failure'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.BridgeRunGeneration(dev, id, req); err == nil || !strings.Contains(err.Error(), "test canvas failure") {
		t.Fatalf("expected canvas write error, got %v", err)
	}
	assertNoBridgeCharges(t, db, dev)
}

func TestBridgeGenerationConcurrentSubmissions(t *testing.T) {
	s, db, dev, id, req := bridgeVideoFixture(t)
	if err := s.checkBridgeTarget(dev.UserID, req.Mode, map[string]any{"type": req.Mode, "metadata": map[string]any{"locked": true}}); err == nil {
		t.Fatal("locked node accepted")
	}
	req.NodeID = "video"
	req.ReferenceImages = []BridgeReferenceImage{{ResourceID: "source-a"}, {ID: "b"}}
	row, err := s.repo.CanvasProjectForUser(dev.UserID, id)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedRevision = row.Revision
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := s.BridgeRunGeneration(dev, id, req)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatalf("want one success, got %v and %v", first, second)
	}
	for _, row := range []any{&model.Task{}, &model.BillingOrder{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("%T count=%d err=%v", row, count, err)
		}
	}
	after, err := s.repo.CanvasProjectForUser(dev.UserID, id)
	if err != nil || after.Revision != row.Revision+1 {
		t.Fatalf("expected exactly one revision: %v", err)
	}
}

func assertNoBridgeCharges(t *testing.T, db *gorm.DB, dev *model.BridgeDevice) {
	t.Helper()
	for _, row := range []any{&model.Task{}, &model.BillingOrder{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("leftover %T count=%d err=%v", row, count, err)
		}
	}
	var account model.CreditAccount
	if err := db.Where("user_id = ?", dev.UserID).First(&account).Error; err != nil || account.ReservedMicrocredits != 0 || account.AvailableMicrocredits != 10000 {
		t.Fatalf("unexpected balance after rollback: %+v %v", account, err)
	}
}
