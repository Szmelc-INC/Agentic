package scan

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Root is one directory tree to scan and what is known about it up front.
type Root struct {
	Path   string        `json:"path"`
	Source string        `json:"source,omitempty"` // block device
	FS     string        `json:"fs,omitempty"`
	Disk   string        `json:"disk,omitempty"` // ssd, hdd or ""
	Mount  bool          `json:"mount"`          // a mount point, not a given path
	On     string        `json:"on,omitempty"`   // the mount point that holds Path
	Used   int64         `json:"used_bytes,omitempty"`
	ETA    time.Duration `json:"eta_ns"`   // 0 = unknown
	Basis  string        `json:"eta_from"` // last scan, file count, used space
}

// Plan is what consent is asked for.
type Plan struct {
	Roots []Root `json:"roots"`

	known       []Root   // every mounted disk, selected or not: walked only as its own root
	mountPoints []string // every mount point: never crossed
}

// ETA adds up the known estimates; the roots are walked one after another.
func (p Plan) ETA() (sum time.Duration, unknown int) {
	for _, r := range p.Roots {
		sum += r.ETA
		if r.ETA == 0 {
			unknown++
		}
	}
	return sum, unknown
}

// With keeps the roots keep says yes to.
func (p Plan) With(keep func(Root) bool) Plan {
	out := p
	out.Roots = nil
	for _, r := range p.Roots {
		if keep(r) {
			out.Roots = append(out.Roots, r)
		}
	}
	return out
}

// Host is where a plan reads the system from; tests replace it.
type Host struct {
	MountInfo string // default /proc/self/mountinfo
	SysBlock  string // default /sys/class/block
	Usage     func(path string) (files, bytes int64, err error)
}

// diskFS are filesystems on local disks. Network, FUSE, overlay and memory
// filesystems are left out (fuseblk is ntfs-3g and friends).
var diskFS = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "btrfs": true, "xfs": true, "f2fs": true, "zfs": true,
	"bcachefs": true, "jfs": true, "reiserfs": true, "ntfs": true, "ntfs3": true, "fuseblk": true, "exfat": true, "vfat": true, "hfsplus": true}

// Rules of thumb for the first estimate, directory entries per second of a
// cold cache; from the second scan on the measured time is used.
const (
	ssdRate      = 50000
	hddRate      = 4000
	bytesPerFile = 1 << 20 // when the filesystem has no file count (btrfs)
)

type mount struct{ dev, root, point, fs, source string }

func parseMounts(r io.Reader) ([]mount, error) {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var out []mount
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		left, right, ok := strings.Cut(sc.Text(), " - ")
		l, r := strings.Fields(left), strings.Fields(right)
		if !ok || len(l) < 6 || len(r) < 2 {
			continue
		}
		out = append(out, mount{dev: l[2], root: unescape.Replace(l[3]), point: unescape.Replace(l[4]), fs: r[0], source: unescape.Replace(r[1])})
	}
	return out, sc.Err()
}

// disks picks the mounts worth a root of their own, sorted by mount point.
func disks(ms []mount) []mount {
	whole := map[string]bool{}
	last := map[string]int{} // the newest mount on a point hides the others
	for i, m := range ms {
		if m.root == "/" {
			whole[m.dev] = true
		}
		last[m.point] = i
	}
	var out []mount
	for i, m := range ms {
		boot := m.point == "/boot" || m.point == "/efi" || strings.HasPrefix(m.point, "/boot/")
		// a bind mount of a directory whose disk is mounted anyway
		bind := m.fs != "btrfs" && m.root != "/" && whole[m.dev]
		if diskFS[m.fs] && last[m.point] == i && !boot && !bind {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].point < out[j].point })
	return out
}

// MakePlan lists every mounted disk, or only paths when given, with an
// estimate per root. It walks nothing.
func (h Host) MakePlan(paths []string, c Cache) (Plan, error) {
	if h.MountInfo == "" {
		h.MountInfo = "/proc/self/mountinfo"
	}
	if h.SysBlock == "" {
		h.SysBlock = "/sys/class/block"
	}
	if h.Usage == nil {
		h.Usage = usage
	}
	var ms []mount
	f, err := os.Open(h.MountInfo)
	if err == nil {
		ms, err = parseMounts(f)
		f.Close()
	}
	if err != nil && len(paths) == 0 {
		return Plan{}, fmt.Errorf("cannot list the mounted disks (give paths instead): %w", err)
	}
	var p Plan
	ids := map[fileID]bool{}
	for _, m := range ms {
		p.mountPoints = append(p.mountPoints, m.point)
	}
	for _, m := range disks(ms) {
		fi, err := os.Stat(m.point)
		if err != nil || !fi.IsDir() {
			continue
		}
		if id, ok := idOf(fi); ok {
			if ids[id] {
				continue // the same tree mounted twice
			}
			ids[id] = true
		}
		p.known = append(p.known, Root{Path: m.point, Source: m.source, FS: m.fs, Mount: true, On: m.point, Disk: h.disk(m.source)})
	}
	if len(paths) == 0 {
		p.Roots = slices.Clone(p.known)
	}
	for _, a := range paths {
		r, err := p.resolve(a)
		if err != nil {
			return Plan{}, err
		}
		if !slices.ContainsFunc(p.Roots, func(o Root) bool { return o.Path == r.Path }) {
			p.Roots = append(p.Roots, r)
		}
	}
	if len(p.Roots) == 0 {
		return p, errors.New("no mounted disk found")
	}
	shared := map[string]int64{} // subvolumes of one btrfs report the same totals
	for _, r := range p.Roots {
		shared[r.Source]++
	}
	for i := range p.Roots {
		h.estimate(&p.Roots[i], max(1, shared[p.Roots[i].Source]), c)
	}
	return p, nil
}

// resolve turns a given path into a root on the disk that holds it.
func (p Plan) resolve(arg string) (Root, error) {
	abs, err := filepath.Abs(arg)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return Root{}, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return Root{}, err
	}
	if !fi.IsDir() {
		return Root{}, fmt.Errorf("%s: not a directory", abs)
	}
	on := ""
	for _, m := range p.mountPoints {
		if under(abs, m) && len(m) > len(on) {
			on = m
		}
	}
	r := Root{} // a tmpfs or network path has no known disk
	for _, k := range p.known {
		if k.Path == on {
			r = k
		}
	}
	r.Path, r.On, r.Mount = abs, on, on == abs
	return r, nil
}

func under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

func (h Host) disk(source string) string {
	dev, err := filepath.EvalSymlinks(source) // /dev/mapper/x → /dev/dm-0
	if err != nil {
		dev = source
	}
	sys, err := filepath.EvalSymlinks(filepath.Join(h.SysBlock, filepath.Base(dev)))
	if err != nil {
		return ""
	}
	for _, d := range []string{sys, filepath.Dir(sys)} { // a partition has no queue of its own
		if b, err := os.ReadFile(filepath.Join(d, "queue", "rotational")); err == nil {
			if n, _ := strconv.Atoi(strings.TrimSpace(string(b))); n == 1 {
				return "hdd"
			}
			return "ssd"
		}
	}
	return ""
}

func (h Host) estimate(r *Root, shared int64, c Cache) {
	files, bytes, err := h.Usage(r.Path)
	if err == nil {
		r.Used = bytes
	}
	if last, ok := c.Roots[r.Path]; ok {
		r.ETA, r.Basis = max(time.Second, time.Duration(last.Seconds*float64(time.Second))), "last scan"
		return
	}
	if err != nil {
		r.Basis = "unknown"
		return
	}
	r.Basis = "file count"
	if files <= 0 {
		files, r.Basis = bytes/bytesPerFile, "used space"
	}
	rate := int64(ssdRate)
	if r.Disk == "hdd" {
		rate = hddRate
	}
	r.ETA = max(time.Second, time.Duration(files/shared/rate)*time.Second)
}
