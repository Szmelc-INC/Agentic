package tts

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

type format struct {
	mime string
	args []string
}

// Formats are OpenAI's response formats. pcm is 24 kHz s16le mono like theirs.
var formats = map[string]format{
	"mp3":  {"audio/mpeg", []string{"-c:a", "libmp3lame", "-q:a", "2", "-write_xing", "0", "-f", "mp3"}},
	"opus": {"audio/ogg", []string{"-c:a", "libopus", "-b:a", "64k", "-f", "ogg"}},
	"aac":  {"audio/aac", []string{"-c:a", "aac", "-b:a", "128k", "-f", "adts"}},
	"flac": {"audio/flac", []string{"-c:a", "flac", "-f", "flac"}},
	"wav":  {"audio/wav", []string{"-c:a", "pcm_s16le", "-bitexact", "-f", "wav"}},
	"pcm":  {"audio/pcm", []string{"-c:a", "pcm_s16le", "-ar", "24000", "-f", "s16le"}},
}

// FormatNames in OpenAI's order.
var FormatNames = []string{"mp3", "opus", "aac", "flac", "wav", "pcm"}

// tempo is ffmpeg's filter for a speed of 0.25 to 4; atempo takes at least 0.5 per step.
func tempo(speed float64) string {
	if speed == 1 {
		return ""
	}
	pre := ""
	if speed < 0.5 {
		pre, speed = "atempo=0.5,", speed/0.5
	}
	return pre + "atempo=" + strconv.FormatFloat(speed, 'f', 4, 64)
}

// queue holds the PCM between a fast engine and a client that may read at playback speed,
// so that a listener does not keep the engine busy.
type queue struct {
	mu   sync.Mutex
	cond *sync.Cond
	buf  bytes.Buffer
	err  error // set by close: io.EOF or why the audio is incomplete
}

func newQueue() *queue { q := &queue{}; q.cond = sync.NewCond(&q.mu); return q }

func (q *queue) Write(b []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return 0, q.err
	}
	defer q.cond.Broadcast()
	return q.buf.Write(b)
}

func (q *queue) Read(b []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.buf.Len() == 0 && q.err == nil {
		q.cond.Wait()
	}
	if q.buf.Len() > 0 {
		return q.buf.Read(b)
	}
	return 0, q.err
}

func (q *queue) close(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err == nil {
		q.err = err
	}
	q.cond.Broadcast()
}

// encode turns s16le mono PCM into a format as it arrives.
func encode(ctx context.Context, in io.Reader, out io.Writer, rate int, f format, speed float64) error {
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "s16le", "-ar", strconv.Itoa(rate), "-ac", "1", "-i", "pipe:0"}
	if t := tempo(speed); t != "" {
		args = append(args, "-af", t)
	}
	args = append(append(args, f.args...), "-flush_packets", "1", "pipe:1")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var msg bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &msg
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_, inErr := io.Copy(stdin, in)
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		if s := strings.TrimSpace(msg.String()); s != "" {
			err = fmt.Errorf("ffmpeg: %s", s)
		}
		return errors.Join(err, inErr)
	}
	return inErr
}

// FixWAV writes the real sizes into the header of a streamed WAV file (the encoder cannot seek back).
func FixWAV(f io.ReadWriteSeeker) error {
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	var h [44]byte
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.ReadFull(f, h[:]); err != nil {
		return fmt.Errorf("not a WAV file: %w", err)
	}
	if string(h[:4]) != "RIFF" || string(h[36:40]) != "data" {
		return errors.New("unexpected WAV header")
	}
	binary.LittleEndian.PutUint32(h[4:], uint32(size-8))
	binary.LittleEndian.PutUint32(h[40:], uint32(size-44))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err = f.Write(h[:])
	return err
}
