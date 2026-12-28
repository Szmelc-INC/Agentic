package scan

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/groq"
)

const secret = "gsk_PLANTEDsecret0123456789"

func write(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func sparse(t *testing.T, p string, n int64) {
	t.Helper()
	write(t, p, "", 0o644)
	if err := os.Truncate(p, n); err != nil {
		t.Fatal(err)
	}
}

// tree is a small disk with one of everything.
func tree(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(d, "home", "u")
	write(t, h+"/.local/bin/codex", "#!", 0o755)
	write(t, h+"/notes/codex", "text", 0o644)
	write(t, h+"/.codex/config.toml", "", 0o644)
	write(t, h+"/.codex/auth.json", secret, 0o600)
	write(t, h+"/web/auth.json", "{}", 0o644)
	write(t, h+"/.codex/sessions/2026/12/rollout-a.jsonl", secret, 0o644)
	write(t, h+"/.codex/sessions/2026/12/rollout-b.jsonl", "", 0o644)
	write(t, h+"/.claude/projects/-p/1.jsonl", "", 0o644)
	write(t, h+"/.claude/projects/-p/1/subagents/2.jsonl", "", 0o644)
	write(t, h+"/.ssh/id.env", "SSH_API_KEY="+secret, 0o600)
	write(t, h+"/p/node_modules/x/.env", "NODE_API_KEY="+secret, 0o600)
	write(t, h+"/p/.env.example", "EXAMPLE_API_KEY=x", 0o644)
	write(t, h+"/p/.env", "GROQ_API_KEY="+secret+"\nEMPTY_API_KEY=\nQUOTED_API_KEY=\"\"\nPORT=80\n"+
		"PEM_SECRET=\"-----BEGIN\n"+secret+"\nINNERPART_KEY="+secret+"\n-----END\"\nAFTER_TOKEN='"+secret+"'\n", 0o600)
	write(t, h+"/.zshrc", "alias x=y\nexport ZSH_API_KEY="+secret+"\n", 0o644)
	sparse(t, h+"/models/big-00001-of-00002.gguf", 2<<20)
	sparse(t, h+"/models/big-00002-of-00002.gguf", 3<<20)
	sparse(t, h+"/models/lora/model.safetensors", 2<<20)
	sparse(t, h+"/models/tiny.gguf", 100)
	sparse(t, h+"/.cache/huggingface/hub/models--org--name/blobs/abc", 4<<20)
	sparse(t, h+"/.cache/huggingface/hub/models--org--name/snapshots/1/model.safetensors", 1<<20)
	write(t, h+"/.cache/huggingface/hub/.locks/models--org--name/x.lock", "", 0o644)
	write(t, h+"/.cache/huggingface/token", secret, 0o600)
	write(t, h+"/web/token", "x", 0o644)
	write(t, d+"/ollama/models/blobs/sha256-1", "", 0o644)
	write(t, d+"/ollama/models/manifests/registry.ollama.ai/library/qwen/7b", `{"layers":[{"size":1000},{"size":24}]}`, 0o644)
	if err := os.Symlink(d, h+"/loop"); err != nil {
		t.Fatal(err)
	}
	return d
}

func scanTree(t *testing.T, plan Plan) map[string]RootResult {
	t.Helper()
	out := map[string]RootResult{}
	if err := Run(context.Background(), plan, nil, func(r RootResult) error { out[r.Path] = r; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScanFinds(t *testing.T) {
	d := tree(t)
	r := scanTree(t, Plan{Roots: []Root{{Path: d}}})[d]
	got := map[string]Item{}
	for _, it := range r.Items {
		rel, _ := filepath.Rel(d, it.Path)
		got[it.Kind+" "+it.Name+" "+rel] = it
	}
	for k, chk := range map[string]func(Item) bool{
		"tool codex home/u/.local/bin/codex":                                       func(i Item) bool { return i.Size == 2 },
		"harness codex home/u/.codex":                                              nil,
		"harness claude-code home/u/.claude":                                       nil,
		"session codex home/u/.codex/sessions":                                     func(i Item) bool { return i.Count == 2 },
		"session claude home/u/.claude/projects":                                   func(i Item) bool { return i.Count == 1 },
		"model big.gguf home/u/models/big-00001-of-00002.gguf":                     nil, // order of a listing is free
		"model lora/model.safetensors home/u/models/lora/model.safetensors":        func(i Item) bool { return i.Size == 2<<20 },
		"model org/name home/u/.cache/huggingface/hub/models--org--name":           func(i Item) bool { return i.Size == 5<<20 },
		"model qwen:7b ollama/models/manifests/registry.ollama.ai/library/qwen/7b": func(i Item) bool { return i.Size == 1024 },
		"key auth.json home/u/.codex/auth.json":                                    nil,
		"key GROQ_API_KEY home/u/p/.env":                                           func(i Item) bool { return i.Note == "provider groq" },
		"key token home/u/.cache/huggingface/token":                                nil,
		"key PEM_SECRET home/u/p/.env":                                             nil,
		"key AFTER_TOKEN home/u/p/.env":                                            nil,
		"key ZSH_API_KEY home/u/.zshrc":                                            nil,
	} {
		it, ok := got[k]
		if !ok && strings.HasPrefix(k, "model big") {
			it, ok = got["model big.gguf home/u/models/big-00002-of-00002.gguf"]
			chk = func(i Item) bool { return i.Size == 5<<20 && i.Count == 2 }
		}
		if !ok || chk != nil && !chk(it) {
			t.Errorf("%s: found %v, %+v", k, ok, it)
		}
		delete(got, k)
	}
	delete(got, "model big.gguf home/u/models/big-00002-of-00002.gguf")
	for k := range got {
		t.Errorf("unexpected finding %q", k)
	}
	if r.Skipped["packages"] != 1 || r.Skipped["private keys"] != 1 {
		t.Errorf("skipped: %v", r.Skipped)
	}
}

// No part of a value reaches the results, the cache file or the rendering.
func TestScanNoValues(t *testing.T) {
	d := tree(t)
	path := filepath.Join(t.TempDir(), "s", "scan.json")
	if err := Run(context.Background(), Plan{Roots: []Root{{Path: d}}}, nil, func(r RootResult) error { return Save(path, r) }); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("cache mode %v", fi.Mode())
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, txt := range []string{string(b), c.Text(ui.New(config.Default().Colors), true, nil), c.Text(ui.New(config.Default().Colors), false, nil)} {
		if !strings.Contains(txt, "GROQ_API_KEY") {
			t.Error("key name missing")
		}
		for _, bad := range []string{"PLANTED", "BEGIN", "INNERPART"} {
			if strings.Contains(txt, bad) {
				t.Errorf("leaked %q", bad)
			}
		}
	}
}

func TestScanCancelKeepsOldResults(t *testing.T) {
	d := tree(t)
	path := filepath.Join(t.TempDir(), "scan.json")
	a, b := filepath.Join(d, "ollama"), filepath.Join(d, "home")
	old := RootResult{Path: b, Entries: 7, Items: []Item{{Kind: KindTool, Name: "old", Path: "/old"}}}
	if err := Save(path, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := Run(ctx, Plan{Roots: []Root{{Path: a}, {Path: b}}}, nil, func(r RootResult) error {
		cancel() // stops before the second root
		return Save(path, r)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	c, _ := Load(path)
	if c.Roots[b].Entries != 7 || c.Roots[a].Entries == 0 {
		t.Errorf("cache after a stopped scan: %+v", c.Roots)
	}
}

func TestSaveCoversSubpaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scan.json")
	for _, r := range []RootResult{{Path: "/home/u/x", On: "/home"}, {Path: "/homework", On: "/"},
		{Path: "/home/disk", On: "/home/disk", Mount: true}, {Path: "/srv/x", On: "/"}, {Path: "/", On: "/", Mount: true}} {
		if err := Save(path, r); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := Load(path)
	if _, ok := c.Roots["/home/u/x"]; !ok || len(c.Roots) != 3 {
		t.Errorf("a scan of / replaced results of other mounts, or kept its own: %v", c.Roots)
	}
	if err := Save(path, RootResult{Path: "/home", On: "/home", Mount: true}); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(path)
	if _, ok := c.Roots["/home/u/x"]; ok || len(c.Roots) != 3 {
		t.Errorf("roots: %v", c.Roots)
	}
}

// Mounts are not crossed, and a tree that is a root of its own is walked once.
func TestScanBoundaries(t *testing.T) {
	d := tree(t)
	home, oll := filepath.Join(d, "home"), filepath.Join(d, "ollama")
	// like a btrfs subvolume: mounted at alias, also reachable below d
	alias := filepath.Join(t.TempDir(), "mnt")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Plan{
		{Roots: []Root{{Path: d}, {Path: home}}, mountPoints: []string{oll}},
		{Roots: []Root{{Path: d}}, mountPoints: []string{oll}, known: []Root{{Path: alias}}}, // taken off by the user
	} {
		res := scanTree(t, p)
		if r := res[d]; len(r.Items) != 0 || r.Skipped["other mounts"] != 1 || r.Skipped["separate roots"] != 1 {
			t.Errorf("outer root: %+v", r)
		}
		if len(p.Roots) == 2 && len(res[home].Items) == 0 {
			t.Error("inner root not walked")
		}
	}
}

func TestScanDenied(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	d := tree(t)
	p := filepath.Join(d, "home", "u", "models")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(p, 0o755)
	if r := scanTree(t, Plan{Roots: []Root{{Path: d}}})[d]; r.Denied != 1 {
		t.Errorf("denied = %d", r.Denied)
	}
}

const mountinfo = `26 1 259:5 / / rw,relatime shared:1 - ext4 /dev/nvme1n1p5 rw
27 26 0:24 / /proc rw - proc proc rw
28 26 0:30 / /tmp rw - tmpfs tmpfs rw
29 26 259:6 / /home rw - ext4 /dev/nvme1n1p6 rw
30 26 0:50 / /mnt/szmelc rw - btrfs /dev/sda1 rw,subvolid=5
31 26 0:50 /@ai /mnt/AI rw - btrfs /dev/sda1 rw,subvolid=263
32 26 259:4 / /boot rw - vfat /dev/nvme1n1p4 rw
33 26 0:60 / /tmp/.mount_X ro - fuse.X.AppImage X ro
34 26 259:6 /u/etc /srv/bind rw - ext4 /dev/nvme1n1p6 rw
35 26 8:9 / /mnt/two\040words rw - xfs /dev/sdb1 rw
36 26 0:70 / /net rw - nfs4 host:/x rw
`

func TestDisks(t *testing.T) {
	ms, err := parseMounts(strings.NewReader(mountinfo))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range disks(ms) {
		got = append(got, m.point)
	}
	if s := strings.Join(got, "|"); s != "/|/home|/mnt/AI|/mnt/szmelc|/mnt/two words" {
		t.Errorf("disks: %s", s)
	}
}

func TestMakePlan(t *testing.T) {
	d := tree(t)
	disk, sys := filepath.Join(d, "home"), t.TempDir()
	write(t, sys+"/devices/sda/queue/rotational", "1\n", 0o644)
	write(t, sys+"/devices/sda/sda1/partition", "1\n", 0o644)
	if err := os.Symlink(sys+"/devices/sda/sda1", sys+"/sda1"); err != nil {
		t.Fatal(err)
	}
	mi := filepath.Join(sys, "mountinfo")
	write(t, mi, "30 26 0:50 / "+disk+" rw - btrfs /dev/sda1 rw\n31 26 0:50 / "+d+"/missing rw - btrfs /dev/sda1 rw\n", 0o644)
	h := Host{MountInfo: mi, SysBlock: sys, Usage: func(string) (int64, int64, error) { return 0, 40000 * bytesPerFile, nil }}
	p, err := h.MakePlan(nil, Cache{})
	if err != nil || len(p.Roots) != 1 {
		t.Fatalf("plan %+v, %v", p, err)
	}
	if r := p.Roots[0]; r.Disk != "hdd" || r.Basis != "used space" || r.ETA != 10*time.Second || !r.Mount {
		t.Errorf("root %+v", r)
	}
	p, err = h.MakePlan([]string{filepath.Join(disk, "u"), filepath.Join(disk, "u", ".")}, Cache{Roots: map[string]RootResult{disk + "/u": {Seconds: 90}}})
	if err != nil || len(p.Roots) != 1 || p.Roots[0].Mount || p.Roots[0].ETA != 90*time.Second || p.Roots[0].Basis != "last scan" {
		t.Errorf("path plan %+v, %v", p, err)
	}
	write(t, mi, "30 26 0:50 / "+disk+" rw - btrfs /dev/sda1 rw\n31 26 0:51 / "+disk+"/u rw - tmpfs tmpfs rw\n", 0o644)
	p, err = h.MakePlan([]string{filepath.Join(disk, "u", "p")}, Cache{})
	if err != nil || p.Roots[0].FS != "" || p.Roots[0].Disk != "" || p.Roots[0].On != filepath.Join(disk, "u") {
		t.Errorf("tmpfs path plan %+v, %v", p, err)
	}
	if _, err := h.MakePlan([]string{filepath.Join(disk, "u", ".zshrc")}, Cache{}); err == nil {
		t.Error("a file is no root")
	}
	if _, err := json.Marshal(p); err != nil {
		t.Error(err)
	}
}

func TestClean(t *testing.T) {
	if got := Clean("a\x1b[31m\n\u202eż"); got != "a·[31m··ż" {
		t.Errorf("%q", got)
	}
}
