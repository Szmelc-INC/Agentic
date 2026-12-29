package scan

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Szmelc-INC/Agentic/internal/agentsess"
	"github.com/Szmelc-INC/Agentic/internal/army"
	"github.com/Szmelc-INC/Agentic/internal/harness"
	"github.com/Szmelc-INC/Agentic/internal/provider"
	"github.com/Szmelc-INC/Agentic/internal/sys"
)

// scope is what a directory inherits from its parents.
type scope struct {
	store    *store // session store the directory belongs to
	storeAt  string
	item     int    // index of the store's or model repo's item, -1 = dropped
	inModel  bool   // inside a Hugging Face cache repo
	manifest string // the Ollama manifests/ directory above
}

// store is a session store of one harness: a directory (path suffix) and the
// files that are one session each (a pattern with "/" is relative to it, one
// without matches the file name at any depth). Same layouts as agentsess.
type store struct{ name, dir, match string }

var stores = []store{
	{agentsess.Claude, ".claude/projects", "*/*.jsonl"},
	{agentsess.Codex, ".codex/sessions", "rollout-*.jsonl"},
	{agentsess.Codex, ".codex/archived_sessions", "rollout-*.jsonl"},
	{agentsess.Gemini, ".gemini/tmp", "*/chats/session-*.json*"},
	{agentsess.Zcode, ".zcode/v2/sessions", "*/sess_*.json"},
	{agentsess.Wrapi, "wrapi/agents", "*/run.json"},
	{agentsess.KindCentrala, ".centrala/ws", "*/MISSION.md"},
	{"board", ".sessions", "*/TASKS.md"},
}

// markers maps a path relative to a home to the harness it configures:
// ".codex" → codex, ".config/opencode" → opencode, ".aider.conf.yml" → aider.
var markers = func() map[string]string {
	out := map[string]string{".zcode": "zcode"}
	for _, n := range harness.Names() {
		h, _ := harness.Get(n)
		for _, p := range h.Paths {
			seg := strings.Split(p, "/")
			if seg[0] == ".config" && len(seg) > 1 {
				out[seg[0]+"/"+seg[1]] = n
			} else {
				out[seg[0]] = n
			}
		}
	}
	return out
}()

// tools are executables worth reporting: every harness binary plus runtimes
// and agents without a harness definition.
var tools = func() map[string]bool {
	out := map[string]bool{}
	for _, n := range harness.Names() {
		if h, _ := harness.Get(n); h.Bin != "" {
			out[h.Bin] = true
		}
	}
	for _, n := range []string{"agentic", "claude-budget", "wrapi", "zcode", "ollama", "llama-server", "llama-cli", "llamafile", "koboldcpp", "vllm",
		"lms", "lm-studio", "local-ai", "whisper-cli", "goose", "crush", "cursor-agent", "amp", "qwen", "kimi", "copilot", "grok"} {
		out[n] = true
	}
	return out
}()

var appImages = regexp.MustCompile(`(?i)(^|[^a-z])(lm-?studio|z-?code|claude|chatgpt|codex|cursor|jan|autoclaw|grok|ollama|msty|gpt4all|koboldcpp)([^a-z]|$)`)

func marker(p string) string {
	base := filepath.Base(p)
	if n := markers[base]; n != "" {
		return n
	}
	return markers[filepath.Base(filepath.Dir(p))+"/"+base]
}

// enter records what the directory itself is and returns the scope of its
// entries.
func (w *walker) enter(dir string, sc scope) scope {
	base := filepath.Base(dir)
	if n := marker(dir); n != "" {
		w.add(Item{Kind: KindHarness, Name: n, Path: dir})
	}
	if sc.store == nil && !sc.inModel {
		for i := range stores {
			if strings.HasSuffix(dir, "/"+stores[i].dir) {
				sc.store, sc.storeAt = &stores[i], dir
				sc.item = -1 // the first session adds the item: an empty store is none
				break
			}
		}
	}
	if repo, ok := strings.CutPrefix(base, "models--"); ok && !sc.inModel && (isDir(dir, "blobs") || isDir(dir, "snapshots")) { // hub/.locks has the same names
		sc = scope{inModel: true, item: w.add(Item{Kind: KindModel, Name: strings.ReplaceAll(repo, "--", "/"), Path: dir, Note: "hugging face cache"})}
	}
	if base == "manifests" && sc.manifest == "" {
		if isDir(filepath.Dir(dir), "blobs") {
			sc.manifest = dir
		}
	}
	return sc
}

func isDir(dir, name string) bool {
	fi, err := os.Lstat(filepath.Join(dir, name))
	return err == nil && fi.IsDir()
}

var (
	shardRE = regexp.MustCompile(`^(.+)-\d{5}-of-\d{5}(\.[a-z]+)$`)
	// generic weight names say nothing without their directory
	genericRE = regexp.MustCompile(`^(model|adapter_model|diffusion_pytorch_model|pytorch_model|consolidated)\b`)
)

// minModel keeps tokenizer stubs and test fixtures out of the model list.
const minModel = 1 << 20

func (w *walker) file(p, name string, e fs.DirEntry, sc scope) {
	typ := e.Type()
	lower := strings.ToLower(name)
	if n := markers[name]; n != "" && typ.IsRegular() {
		w.add(Item{Kind: KindHarness, Name: n, Path: p})
	}
	if tools[name] && strings.HasSuffix(filepath.Dir(p), "bin") {
		if typ&fs.ModeSymlink != 0 {
			w.add(Item{Kind: KindTool, Name: name, Path: p, Note: "link"})
		} else if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			w.add(Item{Kind: KindTool, Name: name, Path: p, Size: fi.Size()})
		}
	}
	if !typ.IsRegular() {
		return
	}
	if strings.HasSuffix(lower, ".appimage") && appImages.MatchString(strings.TrimSuffix(lower, ".appimage")) {
		w.add(Item{Kind: KindTool, Name: name, Path: p, Size: size(e), Note: "AppImage"})
	}
	switch {
	case sc.inModel:
		if sc.item >= 0 {
			w.res.Items[sc.item].Size += size(e)
		}
		return
	case sc.manifest != "":
		w.ollama(p, sc.manifest)
		return
	case sc.store != nil:
		w.session(p, name, sc)
	}
	if strings.HasSuffix(lower, ".gguf") || strings.HasSuffix(lower, ".safetensors") {
		w.model(p, name, size(e))
	}
	if credentialFile(p, name) {
		w.add(Item{Kind: KindKey, Name: name, Path: p, Note: "credential file, not opened"})
	} else if envFile(lower) {
		w.keys(p)
	}
}

func size(e fs.DirEntry) int64 {
	if fi, err := e.Info(); err == nil {
		return fi.Size()
	}
	return 0
}

func (w *walker) model(p, name string, n int64) {
	if n < minModel {
		return
	}
	files := 0
	key := p
	if m := shardRE.FindStringSubmatch(name); m != nil {
		name, key, files = m[1]+m[2], filepath.Join(filepath.Dir(p), m[1]+m[2]), 1
		if i, ok := w.shards[key]; ok {
			if i >= 0 {
				w.res.Items[i].Size += n
				w.res.Items[i].Count++
			}
			return
		}
	}
	if genericRE.MatchString(name) {
		name = filepath.Base(filepath.Dir(p)) + "/" + name
	}
	i := w.add(Item{Kind: KindModel, Name: name, Path: p, Size: n, Count: files})
	if files > 0 {
		w.shards[key] = i
	}
}

// ollama reads <manifests>/<host>/<namespace>/<model>/<tag>.
func (w *walker) ollama(p, manifests string) {
	rel, err := filepath.Rel(manifests, p)
	seg := strings.Split(rel, "/")
	if err != nil || len(seg) != 4 {
		return
	}
	name := seg[2] + ":" + seg[3]
	if seg[1] != "library" {
		name = seg[1] + "/" + name
	}
	it := Item{Kind: KindModel, Name: name, Path: p, Note: "ollama"}
	if f, err := openRegular(p); err == nil {
		var m struct {
			Layers []struct{ Size int64 }
		}
		if json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&m) == nil {
			for _, l := range m.Layers {
				it.Size += l.Size
			}
		}
		f.Close()
	} else {
		w.denied()
	}
	w.add(it)
}

// session counts p on the item of its store.
func (w *walker) session(p, name string, sc scope) {
	target := name
	if strings.Contains(sc.store.match, "/") {
		target, _ = filepath.Rel(sc.storeAt, p)
	}
	if ok, _ := path.Match(sc.store.match, target); !ok {
		return
	}
	key := "store:" + sc.storeAt
	i, ok := w.shards[key]
	if !ok {
		i = w.add(Item{Kind: KindSession, Name: sc.store.name, Path: sc.storeAt})
		w.shards[key] = i
	}
	if i >= 0 {
		w.res.Items[i].Count++
	}
}

// credentialFile names files that hold logins. auth.json and token are common
// names, so they only count inside the directory of their tool.
func credentialFile(p, name string) bool {
	switch name {
	case ".credentials.json", "oauth_creds.json", "auth-store.json", "mcp-auth.json":
		return true
	case "token", "stored_tokens":
		return filepath.Base(filepath.Dir(p)) == "huggingface"
	case "auth.json":
		dir := filepath.Dir(p)
		return marker(dir) != "" || filepath.Base(dir) == "opencode"
	}
	return false
}

var shellFiles = map[string]bool{".bashrc": true, ".bash_profile": true, ".profile": true, ".zshrc": true, ".zshenv": true,
	".zprofile": true, "config.fish": true, ".envrc": true}

func envFile(lower string) bool {
	if shellFiles[lower] {
		return true
	}
	if !strings.HasPrefix(lower, ".env.") && !strings.HasSuffix(lower, ".env") {
		return false
	}
	for _, s := range []string{"example", "sample", "template", "dist"} {
		if strings.Contains(lower, s) {
			return false
		}
	}
	return true
}

// openRegular opens p for reading unless it became a link, pipe or device.
func openRegular(p string) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|sys.NoFollow|sys.NonBlock, 0)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fs.ErrInvalid
	}
	return f, nil
}

func (w *walker) keys(p string) {
	f, err := openRegular(p)
	if err != nil {
		w.denied()
		return
	}
	defer f.Close()
	for _, n := range keyNames(io.LimitReader(f, 256<<10)) {
		note := ""
		if pr := ProviderOf(n); pr != "" {
			note = "provider " + pr
		}
		w.add(Item{Kind: KindKey, Name: n, Path: p, Note: note})
	}
}

var (
	assignRE = regexp.MustCompile(`^\s*(?:export\s+|set\s+(?:-\w+\s+)+)?([A-Za-z_][A-Za-z0-9_]*)(?:\s*=\s*|\s+)(.*)$`)
	keyRE    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{2,63}_(API_?KEY|KEY|TOKEN|SECRET)$`)
)

// keyNames returns the names of secret-looking variables with a value. The
// rest of a quoted value that spans lines is skipped, so no part of a value
// can pass for a name.
func keyNames(r io.Reader) []string {
	var out []string
	seen := map[string]bool{}
	open := byte(0) // the quote a multi-line value waits for
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 512<<10)
	for sc.Scan() {
		line := sc.Text()
		if open != 0 {
			if strings.IndexByte(line, open) >= 0 {
				open = 0
			}
			continue
		}
		m := assignRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		val := strings.TrimSpace(m[2])
		if val != "" && (val[0] == '"' || val[0] == '\'') {
			switch strings.IndexByte(val[1:], val[0]) {
			case -1:
				open = val[0]
			case 0:
				val = "" // empty quotes
			}
		}
		if val == "" || seen[m[1]] || !keyRE.MatchString(m[1]) && ProviderOf(m[1]) == "" {
			continue
		}
		seen[m[1]] = true
		out = append(out, m[1])
	}
	return out
}

// ProviderOf names the registered provider that reads the variable ("" = none).
func ProviderOf(variable string) string {
	for _, n := range provider.Names() {
		if d, ok := provider.Get(n).(army.Described); ok {
			for _, v := range d.KeyEnv() {
				if v == variable {
					return n
				}
			}
		}
	}
	return ""
}
