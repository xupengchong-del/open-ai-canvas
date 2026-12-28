package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"yingce/bridge/internal/identity"
)

func TestGenerationCLIAndStdio(t *testing.T) {
	const helper = "YINGCE_GENERATION_TEST_STDIO"
	if os.Getenv(helper) == "1" {
		if err := runMCP(context.Background()); err != nil {
			t.Fatal(err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	t.Setenv("YINGCE_BRIDGE_HOME", t.TempDir())
	requests := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method != http.MethodPost || r.URL.Path != "/api/bridge/v1/canvases/sample/generate" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "unexpected generation", 400)
			return
		}
		requests <- body
		_, _ = w.Write([]byte(`{"code":0,"data":{"nodeId":"out","revision":6,"task":{"id":"task-test"}}}`))
	}))
	defer srv.Close()
	store, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBinding(&identity.ServerBinding{ServerOrigin: srv.URL, DeviceID: "test"}); err != nil {
		t.Fatal(err)
	}
	defer store.ClearBinding()
	if _, err := store.SaveSecrets(srv.URL, &identity.SecretBundle{AccessToken: "test"}); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGenerationCLIAndStdio$")
	command.Env = append(os.Environ(), helper+"=1")
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, test := range []struct {
		flags []string
		extra string
	}{
		{[]string{"--reference-node", "c", "--reference-node=b", "--reference-node", "d", "--reference-node", "a"}, `"referenceNodeIds":["c","b","d","a"]`},
		{[]string{"--reference-images", `[{"assetId":"asset","storageKey":"resource:item"}]`}, `"referenceImages":[{"assetId":"asset","storageKey":"resource:item"}]`},
	} {
		args := []string{"generate", "sample", "--mode", "video", "--model", "seedance", "--node", "out", "--rev", "5", "--prompt", "演示", "--options", `{"videoSeconds":15,"vquality":"720p"}`}
		if err := runCanvas(ctx, append(args, test.flags...), outputOpts{Quiet: true}); err != nil {
			t.Fatal(err)
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(`{"canvasId":"sample","mode":"video","model":"seedance","prompt":"演示","expectedRevision":5,"nodeId":"out","options":{"videoSeconds":15,"vquality":"720p"},`+test.extra+"}"), &want); err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "yingce_run_generation", Arguments: want})
		if err != nil || result.IsError || len(result.Content) == 0 {
			t.Fatalf("MCP result=%+v err=%v", result, err)
		}
		delete(want, "canvasId")
		for _, name := range []string{"CLI", "MCP"} {
			select {
			case got := <-requests:
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s sent %v, want %v", name, got, want)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
}
