package protocol

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// HappyWan 插件的契约测试全部基于构建产物（.yingce-plugin），不发起任何网络请求。
// 实测契约基准：plugin-packages/happywan-videos/docs/interface.md。
const (
	happyWanProviderID = "happywan-videos"
	happyWanPackage    = "happywan-videos.yingce-plugin"
	happyWanModelID    = "即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)"
)

func happyWanAdapter(t *testing.T) Adapter {
	t.Helper()
	return officialPackageAdapter(t, happyWanPackage, happyWanProviderID)
}

// happyWanManifest 直接读取构建产物里的 manifest，用于核对插件身份与声明式契约本身；
// 行为映射仍一律通过 Adapter 的真跑结果断言。
func happyWanManifest(t *testing.T) Manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "plugin-packages", happyWanPackage))
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := ParsePluginPackage(data)
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err := json.Unmarshal(pkg.ManifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func happyWanBody(t *testing.T, spec RequestSpec) map[string]any {
	t.Helper()
	return manifestTestBody(t, spec)
}

func happyWanBuildCreate(t *testing.T, adapter Adapter, request GenerationRequest) RequestSpec {
	t.Helper()
	create, err := adapter.BuildCreate(context.Background(), RequestContext{Request: request})
	if err != nil {
		t.Fatalf("BuildCreate error: %v; request=%+v", err, request)
	}
	return create
}

// 契约面 1：插件身份、能力、鉴权、轮询间隔、结果下载能力、manifest 声明。
func TestHappyWanProviderIdentityAndContractSurface(t *testing.T) {
	adapter := happyWanAdapter(t)
	info := adapter.Metadata()
	if info.ID != happyWanProviderID {
		t.Fatalf("provider ID = %q, want %q", info.ID, happyWanProviderID)
	}
	if len(info.Categories) != 1 || info.Categories[0] != CapabilityVideo {
		t.Fatalf("capabilities = %v, want [video]", info.Categories)
	}
	if info.Auth.Type != "bearer" || info.Auth.Field != "apiKey" {
		t.Fatalf("auth = %+v, want bearer/apiKey", info.Auth)
	}
	if !info.RequiresPublicMediaURLs {
		t.Fatal("requiresPublicMediaUrls = false, want true")
	}
	if info.PollIntervalSeconds != 5 {
		t.Fatalf("poll interval = %d, want 5", info.PollIntervalSeconds)
	}
	capability, ok := adapter.(ResultCapability)
	if !ok || !capability.ResultAvailable() {
		t.Fatalf("ResultCapability = %v, available = %v; want result operation", ok, ok && capability.ResultAvailable())
	}
	if _, ok := adapter.(ResultAdapter); !ok {
		t.Fatal("adapter does not implement ResultAdapter")
	}

	manifest := happyWanManifest(t)
	if len(manifest.Contributes.Providers) != 1 {
		t.Fatalf("provider count = %d, want 1", len(manifest.Contributes.Providers))
	}
	provider := manifest.Contributes.Providers[0]
	if provider.BaseURL != "https://suanliai.top/v1" {
		t.Fatalf("baseUrl = %q, want https://suanliai.top/v1", provider.BaseURL)
	}
	if provider.Create.Method != "POST" || provider.Create.Path != "/v1/videos" || provider.Create.ContentType != "application/json" {
		t.Fatalf("create operation = %+v, want POST /v1/videos application/json", provider.Create)
	}
	if provider.Poll == nil || provider.Poll.Path != "/v1/videos/{{taskId}}" || provider.Poll.IntervalSeconds == nil || *provider.Poll.IntervalSeconds != 5 {
		t.Fatalf("poll operation = %+v, want GET /v1/videos/{{taskId}} interval 5", provider.Poll)
	}
	if provider.Result == nil || provider.Result.Path != "/v1/videos/{{taskId}}/content" {
		t.Fatalf("result operation = %+v, want GET /v1/videos/{{taskId}}/content", provider.Result)
	}
	response := provider.Response
	if !response.ResultEphemeral {
		t.Fatal("resultEphemeral = false, want true")
	}
	if strings.Join(response.ErrorPaths, ",") != "error.message,error.code" {
		t.Fatalf("errorPaths = %v, want [error.message error.code]", response.ErrorPaths)
	}
}

// 契约面 2：create 请求行、body 字段与类型（seconds 必须是整数，不是字符串）。
func TestHappyWanCreateBodyFieldsAndIntegerSeconds(t *testing.T) {
	adapter := happyWanAdapter(t)
	create := happyWanBuildCreate(t, adapter, GenerationRequest{
		Capability: CapabilityVideo, Model: happyWanModelID, Prompt: "一只猫在海边奔跑",
		Duration: 6, AspectRatio: "9:16", Resolution: "720P",
	})
	if create.Method != "POST" || create.Path != "/v1/videos" || create.ContentType != "application/json" {
		t.Fatalf("create request line = %s %s (%s), want POST /v1/videos (application/json)", create.Method, create.Path, create.ContentType)
	}
	body := happyWanBody(t, create)
	if body["model"] != happyWanModelID {
		t.Fatalf("model = %#v, want %q", body["model"], happyWanModelID)
	}
	if body["prompt"] != "一只猫在海边奔跑" {
		t.Fatalf("prompt = %#v", body["prompt"])
	}
	if body["aspect_ratio"] != "9:16" {
		t.Fatalf("aspect_ratio = %#v, want 9:16", body["aspect_ratio"])
	}
	if body["resolution"] != "720p" {
		t.Fatalf("resolution = %#v, want lower-cased 720p", body["resolution"])
	}

	// manifestTestBody 经过 JSON 往返：整型会变成 float64，字符串不会。
	// 因此下面的类型断言同时排除了 $toString 导致的 "6" 字符串。
	seconds, ok := body["seconds"].(float64)
	if !ok {
		t.Fatalf("seconds = %#v (%T), want a JSON integer (never a string)", body["seconds"], body["seconds"])
	}
	if seconds != math.Trunc(seconds) || seconds != 6 {
		t.Fatalf("seconds = %v, want integer 6", seconds)
	}
	raw, err := json.Marshal(create.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"seconds":6`) {
		t.Fatalf("seconds must be emitted as integer literal, raw body = %s", raw)
	}
}

// 契约面 3：duration <= 0 回落整数 5；aspect_ratio 与 resolution 的缺省值。
func TestHappyWanCreateDefaultsAndOmitEmpty(t *testing.T) {
	adapter := happyWanAdapter(t)
	create := happyWanBuildCreate(t, adapter, GenerationRequest{
		Model: happyWanModelID, Prompt: "默认参数",
	})
	if create.Method != "POST" || create.Path != "/v1/videos" {
		t.Fatalf("create request line = %s %s", create.Method, create.Path)
	}
	body := happyWanBody(t, create)
	seconds, ok := body["seconds"].(float64)
	if !ok || seconds != 5 {
		t.Fatalf("seconds = %#v (%T), want integer 5", body["seconds"], body["seconds"])
	}
	if body["aspect_ratio"] != "16:9" {
		t.Fatalf("aspect_ratio = %#v, want 16:9", body["aspect_ratio"])
	}
	if body["resolution"] != "480p" {
		t.Fatalf("resolution = %#v, want 480p", body["resolution"])
	}
	for _, field := range []string{"images", "videos", "audios"} {
		if value, exists := body[field]; exists {
			t.Fatalf("%s = %#v, want omitted when no media supplied", field, value)
		}
	}
	if _, exists := create.Headers["Idempotency-Key"]; exists {
		t.Fatalf("Idempotency-Key = %q, want omitted when extra.idempotencyKey is absent", create.Headers["Idempotency-Key"])
	}
}

// 契约面 4：resolution 只做大小写归一，不做别名改写；合法值逐个覆盖。
func TestHappyWanCreateResolutionLowerNormalization(t *testing.T) {
	adapter := happyWanAdapter(t)
	for _, tc := range []struct{ name, input, want string }{
		{name: "empty coalesces to default", input: "", want: "480p"},
		{name: "upper case normalized", input: "720P", want: "720p"},
		{name: "already lower preserved", input: "1080p", want: "1080p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create := happyWanBuildCreate(t, adapter, GenerationRequest{Model: happyWanModelID, Prompt: "p", Resolution: tc.input})
			if got := happyWanBody(t, create)["resolution"]; got != tc.want {
				t.Fatalf("resolution = %#v, want %q", got, tc.want)
			}
		})
	}
}

// 契约面 5：三个参考素材字段取 media.value，按 order 排序，空数组由 $omitEmpty 完全省略。
func TestHappyWanCreateReferenceMediaMapping(t *testing.T) {
	adapter := happyWanAdapter(t)
	create := happyWanBuildCreate(t, adapter, GenerationRequest{
		Model: happyWanModelID, Prompt: "带素材",
		Images: []MediaReference{
			{URL: "https://cdn.example/late.png", Order: 2},
			{URL: "https://cdn.example/early.png", Order: 1},
		},
		Videos: []MediaReference{{URL: "https://cdn.example/clip.mp4"}},
		Audios: []MediaReference{{URL: "https://cdn.example/voice.mp3"}},
	})
	body := happyWanBody(t, create)
	for _, tc := range []struct {
		field string
		want  []string
	}{
		{field: "images", want: []string{"https://cdn.example/early.png", "https://cdn.example/late.png"}},
		{field: "videos", want: []string{"https://cdn.example/clip.mp4"}},
		{field: "audios", want: []string{"https://cdn.example/voice.mp3"}},
	} {
		items, ok := body[tc.field].([]any)
		if !ok || len(items) != len(tc.want) {
			t.Fatalf("%s = %#v, want %v", tc.field, body[tc.field], tc.want)
		}
		for i, item := range items {
			value, ok := item.(string)
			if !ok || value != tc.want[i] {
				t.Fatalf("%s[%d] = %#v (%T), want %q", tc.field, i, item, item, tc.want[i])
			}
		}
	}

	partial := happyWanBuildCreate(t, adapter, GenerationRequest{
		Model: happyWanModelID, Prompt: "仅图片",
		Images: []MediaReference{{URL: "https://cdn.example/only.png"}},
	})
	partialBody := happyWanBody(t, partial)
	if _, ok := partialBody["images"]; !ok {
		t.Fatalf("images missing: %#v", partialBody)
	}
	for _, field := range []string{"videos", "audios"} {
		if value, exists := partialBody[field]; exists {
			t.Fatalf("%s = %#v, want omitted when only images supplied", field, value)
		}
	}
}

// 契约面 6：幂等键 Header 必须来自 request.extra.idempotencyKey。
func TestHappyWanCreateIdempotencyHeader(t *testing.T) {
	adapter := happyWanAdapter(t)
	create := happyWanBuildCreate(t, adapter, GenerationRequest{
		Model: happyWanModelID, Prompt: "幂等", Extra: map[string]any{"idempotencyKey": "idem-happywan-001"},
	})
	if got := create.Headers["Idempotency-Key"]; got != "idem-happywan-001" {
		t.Fatalf("Idempotency-Key = %q, want idem-happywan-001 (request.extra.idempotencyKey)", got)
	}
}

// 契约面 7：时长校验——未指定(<=0)合法、2..45 合法，1 与 46 被同一条 validation 拒绝。
func TestHappyWanDurationValidation(t *testing.T) {
	adapter := happyWanAdapter(t)
	const wantMessage = "HappyWan 生成时长须为 2-45 秒的整数"
	for _, tc := range []struct {
		name        string
		duration    int
		wantSeconds float64
		wantError   string
	}{
		{name: "negative falls back to default", duration: -3, wantSeconds: 5},
		{name: "zero falls back to default", duration: 0, wantSeconds: 5},
		{name: "lower bound accepted", duration: 2, wantSeconds: 2},
		{name: "upper bound accepted", duration: 45, wantSeconds: 45},
		{name: "one second rejected by design", duration: 1, wantError: wantMessage},
		{name: "above upper bound rejected", duration: 46, wantError: wantMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create, err := adapter.BuildCreate(context.Background(), RequestContext{Request: GenerationRequest{
				Model: happyWanModelID, Prompt: "时长校验", Duration: tc.duration,
			}})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("duration=%d error = %v, want message containing %q", tc.duration, err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("duration=%d unexpectedly rejected: %v", tc.duration, err)
			}
			seconds, ok := happyWanBody(t, create)["seconds"].(float64)
			if !ok || seconds != tc.wantSeconds {
				t.Fatalf("duration=%d seconds = %#v (%T), want integer %v", tc.duration, seconds, seconds, tc.wantSeconds)
			}
		})
	}
}

// 契约面 8：poll 路径插值与 intervalSeconds。
func TestHappyWanPollPathAndInterval(t *testing.T) {
	adapter := happyWanAdapter(t)
	poll, err := adapter.BuildPoll(context.Background(), PollContext{TaskID: "task_happy_1"})
	if err != nil {
		t.Fatal(err)
	}
	if poll.Method != "GET" || poll.Path != "/v1/videos/task_happy_1" {
		t.Fatalf("poll = %s %s, want GET /v1/videos/task_happy_1", poll.Method, poll.Path)
	}
	if got := adapter.Metadata().PollIntervalSeconds; got != 5 {
		t.Fatalf("poll interval = %d, want 5", got)
	}
}

// 契约面 9：result 备用下载路径与 Accept 头。
func TestHappyWanResultPathAndAcceptHeader(t *testing.T) {
	adapter := happyWanAdapter(t)
	resultAdapter, ok := adapter.(ResultAdapter)
	if !ok {
		t.Fatal("adapter does not implement ResultAdapter")
	}
	result, err := resultAdapter.BuildResult(context.Background(), PollContext{TaskID: "task_happy_1"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Method != "GET" || result.Path != "/v1/videos/task_happy_1/content" {
		t.Fatalf("result = %s %s, want GET /v1/videos/task_happy_1/content", result.Method, result.Path)
	}
	if got := result.Headers["Accept"]; got != "video/mp4" {
		t.Fatalf("Accept = %q, want video/mp4", got)
	}
}

// 契约面 10：实测受理响应（queued）映射为 pending，taskId 取 id，且不携带结果。
func TestHappyWanParseCreateAcceptedResponse(t *testing.T) {
	adapter := happyWanAdapter(t)
	created, err := adapter.ParseCreate(context.Background(), []byte(
		`{"created_at":1796712718,"id":"task_sQI123","object":"video","progress":0,"status":"queued","task_id":"task_sQI123"}`))
	if err != nil {
		t.Fatal(err)
	}
	if created.TaskID != "task_sQI123" {
		t.Fatalf("taskId = %q, want task_sQI123 (id wins over task_id)", created.TaskID)
	}
	if created.Status != StatusPending {
		t.Fatalf("status = %q, want pending for queued", created.Status)
	}
	if created.Result != nil {
		t.Fatalf("result = %#v, want nil on acceptance response", created.Result)
	}
	if created.Message != "" {
		t.Fatalf("message = %q, want empty", created.Message)
	}
}

// 契约面 11：response.taskId / status / message 三个 coalesce 链逐项覆盖。
func TestHappyWanResponseCoalesceChains(t *testing.T) {
	adapter := happyWanAdapter(t)
	for _, tc := range []struct {
		name, body, wantTaskID, wantStatus, wantMessage string
	}{
		{name: "task_id fallback", body: `{"task_id":"t2"}`, wantTaskID: "t2", wantStatus: string(StatusPending)},
		{name: "taskId fallback", body: `{"taskId":"t3"}`, wantTaskID: "t3", wantStatus: string(StatusPending)},
		{name: "taskId literal fallback", body: `{"object":"video"}`, wantTaskID: "taskId", wantStatus: string(StatusPending)},
		{name: "state fallback", body: `{"id":"t4","state":"in_progress"}`, wantTaskID: "t4", wantStatus: string(StatusProcessing)},
		{name: "message from error", body: `{"status":"failed","id":"t5","error":{"message":"上游错误"},"message":"备用"}`, wantTaskID: "t5", wantStatus: string(StatusFailed), wantMessage: "上游错误"},
		{name: "message fallback", body: `{"status":"failed","id":"t6","message":"备用"}`, wantTaskID: "t6", wantStatus: string(StatusFailed), wantMessage: "备用"},
		{name: "fail_reason fallback", body: `{"status":"failed","id":"t7","fail_reason":"原因"}`, wantTaskID: "t7", wantStatus: string(StatusFailed), wantMessage: "原因"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := adapter.ParsePoll(context.Background(), PollContext{TaskID: "seed"}, []byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if state.TaskID != tc.wantTaskID {
				t.Fatalf("taskId = %q, want %q", state.TaskID, tc.wantTaskID)
			}
			if string(state.Status) != tc.wantStatus {
				t.Fatalf("status = %q, want %q", state.Status, tc.wantStatus)
			}
			if state.Message != tc.wantMessage {
				t.Fatalf("message = %q, want %q", state.Message, tc.wantMessage)
			}
		})
	}
}

// 契约面 12：实测中间 / 完成 / 失败三态响应映射（受理态见 TestHappyWanParseCreateAcceptedResponse）。
func TestHappyWanParsePollLifecycleStates(t *testing.T) {
	adapter := happyWanAdapter(t)
	for _, tc := range []struct {
		name, body     string
		wantStatus     Status
		wantMessage    string
		wantVideos     int
		wantFirstVideo string
	}{
		{
			name:       "in progress",
			body:       `{"status":"in_progress","progress":30,"task_id":"task_happy_2"}`,
			wantStatus: StatusProcessing,
		},
		{
			name:           "completed with signed url and null error",
			body:           `{"status":"completed","progress":100,"delivery_status":"local_ready","url":"https://suanliai.top/v1/videos/task_happy_2/content?expires=1&video_signature=sig","video_url":"https://suanliai.top/v1/videos/task_happy_2/content?expires=1&video_signature=sig","result_url":"https://suanliai.top/v1/videos/task_happy_2/content?expires=1&video_signature=sig","download_url":"https://suanliai.top/v1/videos/task_happy_2/content?expires=1&video_signature=sig&download=1","error":null}`,
			wantStatus:     StatusSucceeded,
			wantVideos:     1,
			wantFirstVideo: "https://suanliai.top/v1/videos/task_happy_2/content?expires=1&video_signature=sig",
		},
		{
			name:        "failed with error.message",
			body:        `{"status":"failed","error":{"message":"生成失败，本次不扣费"}}`,
			wantStatus:  StatusFailed,
			wantMessage: "生成失败，本次不扣费",
		},
		{
			name:       "errorPaths code turns queued into failed",
			body:       `{"status":"queued","error":{"code":"E_UPSTREAM"}}`,
			wantStatus: StatusFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := adapter.ParsePoll(context.Background(), PollContext{TaskID: "task_happy_2"}, []byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if state.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", state.Status, tc.wantStatus)
			}
			if state.Message != tc.wantMessage {
				t.Fatalf("message = %q, want %q", state.Message, tc.wantMessage)
			}
			if tc.wantVideos == 0 {
				if state.Result != nil && len(state.Result.Videos) != 0 {
					t.Fatalf("videos = %#v, want none", state.Result.Videos)
				}
				return
			}
			if state.Result == nil || len(state.Result.Videos) != tc.wantVideos {
				t.Fatalf("result = %#v, want %d video(s)", state.Result, tc.wantVideos)
			}
			if state.Result.Videos[0].URL != tc.wantFirstVideo {
				t.Fatalf("video URL = %q, want %q", state.Result.Videos[0].URL, tc.wantFirstVideo)
			}
		})
	}
}

// 契约面 13：videos 的 8 条 coalesce 路径各自可解析，且结果标记为临时地址。
func TestHappyWanVideosCoalescePaths(t *testing.T) {
	adapter := happyWanAdapter(t)
	paths := []struct{ name, body, want string }{
		{name: "url", body: `{"url":"https://cdn.example/01.mp4"}`, want: "https://cdn.example/01.mp4"},
		{name: "video_url", body: `{"video_url":"https://cdn.example/02.mp4"}`, want: "https://cdn.example/02.mp4"},
		{name: "result_url", body: `{"result_url":"https://cdn.example/03.mp4"}`, want: "https://cdn.example/03.mp4"},
		{name: "download_url", body: `{"download_url":"https://cdn.example/04.mp4"}`, want: "https://cdn.example/04.mp4"},
		{name: "metadata.direct_url", body: `{"metadata":{"direct_url":"https://cdn.example/05.mp4"}}`, want: "https://cdn.example/05.mp4"},
		{name: "data.url", body: `{"data":{"url":"https://cdn.example/06.mp4"}}`, want: "https://cdn.example/06.mp4"},
		{name: "data.video_url", body: `{"data":{"video_url":"https://cdn.example/07.mp4"}}`, want: "https://cdn.example/07.mp4"},
		{name: "data.download_url", body: `{"data":{"download_url":"https://cdn.example/08.mp4"}}`, want: "https://cdn.example/08.mp4"},
	}
	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			state, err := adapter.ParsePoll(context.Background(), PollContext{TaskID: "task_happy_3"}, []byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if state.Result == nil || len(state.Result.Videos) != 1 {
				t.Fatalf("result = %#v, want exactly one video from %s", state.Result, tc.name)
			}
			video := state.Result.Videos[0]
			if video.URL != tc.want {
				t.Fatalf("video URL = %q, want %q", video.URL, tc.want)
			}
			if video.Kind != "video" {
				t.Fatalf("video kind = %q, want video", video.Kind)
			}
			if !video.Ephemeral {
				t.Fatal("video.Ephemeral = false, want true (signed temporary URL)")
			}
		})
	}

	precedence, err := adapter.ParsePoll(context.Background(), PollContext{TaskID: "task_happy_3"},
		[]byte(`{"url":"","video_url":"https://cdn.example/second.mp4","result_url":"https://cdn.example/third.mp4"}`))
	if err != nil {
		t.Fatal(err)
	}
	if precedence.Result == nil || len(precedence.Result.Videos) != 1 || precedence.Result.Videos[0].URL != "https://cdn.example/second.mp4" {
		t.Fatalf("coalesce precedence result = %#v, want video_url after empty url", precedence.Result)
	}
}

// 契约面 14：resultEphemeral 的声明值与解析后的运行时标记一致。
func TestHappyWanResultEphemeralFlag(t *testing.T) {
	manifest := happyWanManifest(t)
	response := manifest.Contributes.Providers[0].Response
	if !response.ResultEphemeral {
		t.Fatal("manifest response.resultEphemeral = false, want true")
	}
	adapter := happyWanAdapter(t)
	state, err := adapter.ParsePoll(context.Background(), PollContext{TaskID: "task_happy_4"},
		[]byte(`{"status":"completed","url":"https://cdn.example/ephemeral.mp4"}`))
	if err != nil {
		t.Fatal(err)
	}
	if state.Result == nil || len(state.Result.Videos) != 1 {
		t.Fatalf("result = %#v, want one video", state.Result)
	}
	if !state.Result.Videos[0].Ephemeral {
		t.Fatal("parsed video ephemeral = false, want true")
	}
}
