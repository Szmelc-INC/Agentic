package tts

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The test binary doubles as the worker: TTS_FAKE=1 speaks the protocol of worker.py.
func TestMain(m *testing.M) {
	if os.Getenv("TTS_FAKE") != "" {
		fakeWorker()
		return
	}
	os.Exit(m.Run())
}

func fakeWorker() {
	frame := func(k byte, b []byte) {
		h := binary.LittleEndian.AppendUint32([]byte{k}, uint32(len(b)))
		_, _ = os.Stdout.Write(append(h, b...))
	}
	if os.Args[len(os.Args)-1] == "noload" {
		frame('X', []byte("no model here"))
		return
	}
	frame('R', []byte(`{"rate":24000}`))
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var q request
		_ = json.Unmarshal(in.Bytes(), &q)
		switch {
		case strings.Contains(q.Text, "refuse"):
			frame('X', []byte("cannot say that"))
			continue
		case strings.Contains(q.Text, "die"):
			os.Exit(1)
		}
		frame('A', make([]byte, 24000)) // 0.5 s
		if strings.Contains(q.Text, "hang") {
			time.Sleep(time.Hour)
		}
		frame('A', make([]byte, 24000))
		frame('E', nil)
	}
}

type fixture struct {
	pool *Pool
	url  string
	why  atomic.Value // why the GPU is blocked
	args map[string]string
}

// setup serves a CPU engine and a GPU engine "big", both faked.
func setup(t *testing.T) *fixture {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	t.Setenv("TTS_FAKE", "1")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	big := Engine{Name: "big", GPU: true, NeedVRAM: 1000, Female: []string{"ania"}}
	Engines["big"] = big
	if err := writeFile(filepath.Join(big.Dir(), ".tts-ok"), nil); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.GPUEngine = "big"
	f := &fixture{pool: NewPool(cfg, io.Discard), args: map[string]string{}}
	f.why.Store("")
	f.pool.blocked = func(context.Context) string { return f.why.Load().(string) }
	f.pool.free = func() (uint64, bool) { return 1000, true }
	f.pool.command = func(e Engine) ([]string, error) { return []string{os.Args[0], f.args[e.Name]}, nil }
	srv := httptest.NewServer((&Server{Pool: f.pool}).Handler())
	f.url = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.pool.Watch(ctx); close(done) }()
	t.Cleanup(func() { srv.Close(); cancel(); <-done; delete(Engines, "big") })
	return f
}

func (f *fixture) say(t *testing.T, body string) (*http.Response, []byte, error) {
	t.Helper()
	res, err := http.Post(f.url+"/v1/audio/speech", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res, b, err
}

func TestAutoPrefersGPUAndFallsBack(t *testing.T) {
	f := setup(t)
	want := func(engine, fallback string) {
		t.Helper()
		res, b, err := f.say(t, `{"model":"tts-1","voice":"alloy","input":"Hello","response_format":"pcm"}`)
		if err != nil || res.StatusCode != 200 || len(b) != 48000 {
			t.Fatalf("%v %d %d bytes", err, res.StatusCode, len(b))
		}
		if got := res.Header.Get(EngineHeader); got != engine {
			t.Errorf("spoken by %q, want %q", got, engine)
		}
		if got := res.Header.Get("X-TTS-Fallback"); !strings.Contains(got, fallback) || (fallback == "") != (got == "") {
			t.Errorf("fallback %q, want %q", got, fallback)
		}
	}
	want("big", "")
	f.why.Store("a game runs")
	f.pool.Step(context.Background())
	if w := f.pool.slots["big"].w; !w.dead() {
		t.Error("the GPU worker survived a closed gate")
	}
	want("supertonic", "a game runs")
	f.why.Store("")
	want("big", "") // comes back, so the lock was released too
	f.pool.slots["big"].w.kill("test")
	f.pool.free = func() (uint64, bool) { return 999, true }
	want("supertonic", "video memory")
	f.pool.free = func() (uint64, bool) { return 0, false }
	f.args["big"] = "noload"
	want("supertonic", "no model here")
}

func TestNamedGPUEngineIsRefusedNotReplaced(t *testing.T) {
	f := setup(t)
	f.why.Store("ollama holds x")
	res, b, _ := f.say(t, `{"model":"big","input":"Hello"}`)
	if res.StatusCode != 503 || !strings.Contains(string(b), `"code":"engine_blocked"`) || !strings.Contains(string(b), "ollama holds x") {
		t.Errorf("%d %s", res.StatusCode, b)
	}
}

// The gate closes in the middle of a sentence: the worker goes away and the client sees a cut stream.
func TestYieldWhileSpeaking(t *testing.T) {
	f := setup(t)
	time.AfterFunc(300*time.Millisecond, func() { f.why.Store("dnd"); f.pool.Step(context.Background()) })
	res, _, err := f.say(t, `{"model":"big","input":"hang","response_format":"pcm"}`)
	if res.StatusCode != 200 || err == nil {
		t.Errorf("status %d, err %v: want a broken body", res.StatusCode, err)
	}
	if res, _, err := f.say(t, `{"model":"auto","input":"again"}`); err != nil || res.Header.Get(EngineHeader) != "supertonic" {
		t.Errorf("after the yield: %v, engine %q", err, res.Header.Get(EngineHeader))
	}
}

func TestWorkerFailures(t *testing.T) {
	f := setup(t)
	if res, b, _ := f.say(t, `{"model":"supertonic","input":"refuse"}`); res.StatusCode != 500 || !strings.Contains(string(b), "cannot say that") {
		t.Errorf("refused: %d %s", res.StatusCode, b)
	}
	first := f.pool.slots["supertonic"].w
	if res, _, _ := f.say(t, `{"model":"supertonic","input":"die"}`); res.StatusCode != 503 {
		t.Errorf("crash: %d", res.StatusCode)
	}
	if res, _, err := f.say(t, `{"model":"supertonic","input":"fine"}`); res.StatusCode != 200 || err != nil {
		t.Errorf("after a crash: %d %v", res.StatusCode, err)
	}
	if f.pool.slots["supertonic"].w == first {
		t.Error("the dead worker is still in use")
	}
}

func TestIdleUnload(t *testing.T) {
	f := setup(t)
	f.say(t, `{"model":"supertonic","input":"fine"}`)
	w := f.pool.slots["supertonic"].w
	f.pool.Step(context.Background())
	if w.dead() {
		t.Fatal("unloaded too early")
	}
	f.pool.slots["supertonic"].mu.Lock()
	f.pool.slots["supertonic"].last = time.Now().Add(-time.Hour)
	f.pool.slots["supertonic"].mu.Unlock()
	f.pool.Step(context.Background())
	if !w.dead() {
		t.Error("still loaded after an hour")
	}
}

func TestRequestsAreChecked(t *testing.T) {
	f := setup(t)
	for body, want := range map[string]int{
		`{"input":""}`: 400, `{`: 400, `{"input":"a","speed":9}`: 400, `{"input":"a","response_format":"exe"}`: 400,
		`{"input":"a","model":"nope"}`: 404, `{"input":"a","voice":"nope"}`: 400, `{"input":"a","language":"xx"}`: 400,
		`{"input":"` + strings.Repeat("a", MaxInput+1) + `"}`: 400,
		`{"input":"a","voice":{"id":"M1"},"speed":0.25}`:      200, `{"input":"a","stream_format":"sse"}`: 200,
	} {
		if res, b, _ := f.say(t, body); res.StatusCode != want {
			t.Errorf("%.60s: %d, want %d (%.100s)", body, res.StatusCode, want, b)
		}
	}
	res, err := http.Post(f.url+"/v1/audio/speech", "text/plain", strings.NewReader(`{"input":"a"}`))
	if err != nil || res.StatusCode != 415 {
		t.Errorf("a cross-site form post: %v %d", err, res.StatusCode)
	}
	req, _ := http.NewRequest("GET", f.url+"/health", nil)
	req.Host = "evil.example"
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 403 {
		t.Errorf("DNS rebinding: %v %d", err, res.StatusCode)
	}
	f.pool.cfg.APIKey = "k"
	if res, err := http.Get(f.url + "/health"); err != nil || res.StatusCode != 401 {
		t.Errorf("no key: %v %d", err, res.StatusCode)
	}
	if _, err := (Client{Base: f.url, Key: "k"}).Health(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestGPULockIsExclusive(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a, err := lockGPU()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockGPU(); err == nil {
		t.Error("two owners")
	}
	a.Close()
	if b, err := lockGPU(); err != nil {
		t.Error(err)
	} else {
		b.Close()
	}
}

func TestOllamaBusy(t *testing.T) {
	body := `{"models":[{"name":"q","size_vram":5}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
	if got := ollamaBusy(context.Background(), srv.URL); got != "ollama holds q" {
		t.Errorf("%q", got)
	}
	body = `{"models":[{"name":"q","size_vram":0}]}`
	if got := ollamaBusy(context.Background(), srv.URL); got != "" {
		t.Errorf("a CPU model blocks the GPU: %q", got)
	}
	body = `oops`
	if got := ollamaBusy(context.Background(), srv.URL); got == "" {
		t.Error("an unreadable answer must count as busy")
	}
	srv.Close()
	if got := ollamaBusy(context.Background(), srv.URL); got != "" {
		t.Errorf("no ollama: %q", got)
	}
}

func TestFreeVRAM(t *testing.T) {
	d := t.TempDir()
	for f, v := range map[string]string{"a/mem_info_vram_total": "10", "a/mem_info_vram_used": "1", "b/mem_info_vram_total": "100\n", "b/mem_info_vram_used": "30\n"} {
		if err := writeFile(filepath.Join(d, f), []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if free, ok := freeVRAM(d + "/*/mem_info_vram_total"); !ok || free != 70 {
		t.Errorf("%d %v", free, ok)
	}
	if _, ok := freeVRAM(d + "/none*"); ok {
		t.Error("no card, yet ok")
	}
}

func TestConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x", "config.json")
	if err := InitConfig(p); err != nil {
		t.Fatal(err)
	}
	if err := InitConfig(p); err == nil {
		t.Error("init overwrote a config")
	}
	if c, err := LoadConfig(p); err != nil || c != DefaultConfig() {
		t.Errorf("%+v %v", c, err)
	}
	for _, s := range []string{`{"listen":"0.0.0.0:1"}`, `{"engine":"x"}`, `{"cpu_idle":"soon"}`, `{"lang":"de"}`, `{`} {
		_ = os.WriteFile(p, []byte(s), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%s passes", s)
		}
	}
	_ = os.WriteFile(p, []byte(`{"listen":"0.0.0.0:1","api_key":"k"}`), 0o600)
	if _, err := LoadConfig(p); err != nil {
		t.Error(err)
	}
}

func TestVoice(t *testing.T) {
	e := Engines["supertonic"]
	for in, want := range map[string]string{"": "F1", "m2": "M2", "male": "M1", "coral": "F2", "onyx": "M5", "cedar": "M2"} {
		if got, err := e.Voice(in); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := e.Voice("bob"); err == nil {
		t.Error("bob exists")
	}
	if _, err := (Engine{Name: "x", Female: []string{"a"}}).Voice("onyx"); err == nil {
		t.Error("a man's name got a woman's voice")
	}
}

func TestFixWAV(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	var b bytes.Buffer
	if err := encode(context.Background(), bytes.NewReader(make([]byte, 4800)), &b, 24000, formats["wav"], 1); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "a.wav")
	_ = os.WriteFile(p, b.Bytes(), 0o600)
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := FixWAV(f); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if n := binary.LittleEndian.Uint32(got[40:]); n != 4800 || len(got) != 4844 {
		t.Errorf("data size %d in a file of %d", n, len(got))
	}
}

func TestQueueKeepsTheReason(t *testing.T) {
	q := newQueue()
	_, _ = q.Write([]byte("ab"))
	boom := errors.New("boom")
	q.close(boom)
	b, err := io.ReadAll(q)
	if string(b) != "ab" || !errors.Is(err, boom) {
		t.Errorf("%q %v", b, err)
	}
}
