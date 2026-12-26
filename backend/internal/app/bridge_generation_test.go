package app

import (
	"testing"
)

func TestFindBridgeGenerationOption(t *testing.T) {
	catalog := DramaModelCatalog{Options: map[string][]DramaModelOption{
		"image": {
			{Choice: DramaModelChoice{LogicalModelID: "lm-1", ChannelID: "ch-1", ModelKey: "img-a", Label: "图片A"}, Capability: "image", Label: "图片A"},
			{Choice: DramaModelChoice{ChannelID: "ch-2", ModelKey: "img-b", Label: "图片B"}, Capability: "image", Label: "图片B"},
		},
		"video": {
			{Choice: DramaModelChoice{ChannelID: "ch-3", ModelKey: "vid-a", Label: "视频A"}, Capability: "video", Label: "视频A"},
		},
	}}
	for _, ref := range []string{"lm-1", "img-a", "图片A", "ch-2::img-b", "img-b", "图片B"} {
		if _, ok := findBridgeGenerationOption(catalog, "image", ref); !ok {
			t.Fatalf("expected image model match for %q", ref)
		}
	}
	if _, ok := findBridgeGenerationOption(catalog, "video", "vid-a"); !ok {
		t.Fatal("expected video model match")
	}
	if _, ok := findBridgeGenerationOption(catalog, "video", "img-a"); ok {
		t.Fatal("image model must not match video mode")
	}
	if _, ok := findBridgeGenerationOption(catalog, "image", "missing"); ok {
		t.Fatal("unknown model must not match")
	}
}

func TestBridgeRunGenerationValidatesBeforeCreatingTask(t *testing.T) {
	svc, userID := newBridgeTestService(t, true)
	dev := pairTestBridgeDevice(t, svc, userID)

	if _, err := svc.BridgeRunGeneration(dev, "missing-canvas", BridgeGenerationRequest{Mode: "image", Prompt: "p", Model: "m"}); err == nil {
		t.Fatal("expected canvas not found error")
	}
	if _, err := svc.BridgeRunGeneration(dev, "missing-canvas", BridgeGenerationRequest{Mode: "audio", Prompt: "p", Model: "m"}); err == nil {
		t.Fatal("expected unsupported mode error")
	}
}
