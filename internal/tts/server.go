package tts

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// MaxInput is the longest text of one request in characters (OpenAI stops at 4096).
const MaxInput = 20000

// EngineHeader names the engine that spoke.
const EngineHeader = "X-TTS-Engine"

// Speech is the body of POST /v1/audio/speech. Language is our extension; Model takes an engine name,
// "auto" or any OpenAI model name (= auto).
type Speech struct {
	Model        string   `json:"model"`
	Input        string   `json:"input"`
	Voice        voiceArg `json:"voice"`
	Format       string   `json:"response_format,omitempty"`
	Speed        float64  `json:"speed,omitempty"`
	StreamFormat string   `json:"stream_format,omitempty"`
	Instructions string   `json:"instructions,omitempty"` // accepted, not used
	Language     string   `json:"language,omitempty"`
}

// voiceArg is a name or OpenAI's {"id": "name"}.
type voiceArg string

func (v *voiceArg) UnmarshalJSON(b []byte) error {
	var o struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &o) == nil && o.ID != "" {
		*v = voiceArg(o.ID)
		return nil
	}
	return json.Unmarshal(b, (*string)(v))
}

// SetVoice names the voice.
func (q *Speech) SetVoice(name string) { q.Voice = voiceArg(name) }

// Server is the HTTP side of the pool.
type Server struct {
	Pool    *Pool
	Version string
}

// Handler serves the OpenAI endpoints plus /health and /v1/audio/voices.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/audio/speech", s.speech)
	mux.HandleFunc("GET /v1/models", s.models)
	mux.HandleFunc("GET /v1/audio/voices", s.voices)
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "not_found", "", "no such endpoint: "+r.Method+" "+r.URL.Path)
	})
	return s.protect(mux)
}

// protect checks the key, and on a keyless loopback server the Host header, so that a web page cannot
// reach it through DNS rebinding. Cross-site POSTs fail on the JSON content type (no CORS headers here).
func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := s.Pool.cfg.APIKey; key != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(key)) != 1 {
				fail(w, http.StatusUnauthorized, "invalid_api_key", "", "wrong or missing API key")
				return
			}
		} else if host, _, err := net.SplitHostPort(r.Host); (err == nil && !loopback(host)) || (err != nil && !loopback(strings.Trim(r.Host, "[]"))) {
			fail(w, http.StatusForbidden, "forbidden_host", "", "unexpected Host header")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// fail answers in OpenAI's error shape.
func fail(w http.ResponseWriter, status int, code, param, msg string) {
	typ := "invalid_request_error"
	if status >= 500 {
		typ = "server_error"
	}
	var p any
	if param != "" {
		p = param
	}
	reply(w, status, map[string]any{"error": map[string]any{"message": msg, "type": typ, "param": p, "code": code}})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	reply(w, 200, Health{Status: "ok", Version: s.Version, PID: os.Getpid(), Engine: s.Pool.cfg.Engine, Engines: s.Pool.States(r.Context())})
}

func (s *Server) models(w http.ResponseWriter, _ *http.Request) {
	list := []map[string]any{}
	for _, n := range append([]string{Auto}, EngineNames()...) {
		if n == Auto || Engines[n].Ready() {
			list = append(list, map[string]any{"id": n, "object": "model", "created": 0, "owned_by": "local"})
		}
	}
	reply(w, 200, map[string]any{"object": "list", "data": list})
}

func (s *Server) voices(w http.ResponseWriter, _ *http.Request) {
	out := map[string][]string{}
	for _, n := range EngineNames() {
		out[n] = Engines[n].Voices()
	}
	reply(w, 200, map[string]any{"voices": out})
}

func (s *Server) speech(w http.ResponseWriter, r *http.Request) {
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "", "send Content-Type: application/json")
		return
	}
	var q Speech
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&q); err != nil {
		fail(w, 400, "invalid_json", "", "bad JSON: "+err.Error())
		return
	}
	bad := func(param, f string, a ...any) { fail(w, 400, "invalid_value", param, fmt.Sprintf(f, a...)) }
	q.Input = strings.TrimSpace(q.Input)
	if q.Input == "" {
		bad("input", "input is empty")
		return
	}
	if n := len([]rune(q.Input)); n > MaxInput {
		bad("input", "input has %d characters, the limit is %d", n, MaxInput)
		return
	}
	if q.Format == "" {
		q.Format = "mp3"
	}
	f, ok := formats[q.Format]
	if !ok {
		bad("response_format", "unknown response_format %q (have %s)", q.Format, strings.Join(FormatNames, ", "))
		return
	}
	if q.Speed == 0 {
		q.Speed = 1
	}
	if q.Speed < 0.25 || q.Speed > 4 {
		bad("speed", "speed must be from 0.25 to 4")
		return
	}
	if q.StreamFormat != "" && q.StreamFormat != "audio" && q.StreamFormat != "sse" {
		bad("stream_format", "stream_format must be audio or sse")
		return
	}
	switch q.Language {
	case "":
		q.Language = DetectLang(q.Input, s.Pool.cfg.Lang)
	case "pl", "en":
	default:
		bad("language", "language must be pl or en")
		return
	}
	name := q.Model
	if strings.HasPrefix(name, "tts-") || strings.HasPrefix(name, "gpt-") {
		name = "" // a client with OpenAI's names built in
	}
	order, err := s.Pool.Order(name)
	if err != nil {
		fail(w, 404, "model_not_found", "model", err.Error())
		return
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		fail(w, 500, "no_ffmpeg", "", "ffmpeg is not installed")
		return
	}
	s.speak(w, r, q, f, order)
}

// speak tries the engines in order. Once audio is out, there is no way back: a failure then cuts the connection.
func (s *Server) speak(w http.ResponseWriter, r *http.Request, q Speech, f format, order []Engine) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	voice := string(q.Voice)
	if voice == "" {
		voice = s.Pool.cfg.Voice
	}
	var last error
	for i, e := range order {
		v, err := e.Voice(voice)
		if err != nil && len(order) > 1 && i < len(order)-1 {
			last = err // another engine may know this voice
			continue
		}
		if err != nil {
			fail(w, 400, "invalid_value", "voice", err.Error())
			return
		}
		text := q.Input
		if e.Spell && q.Language == "pl" {
			text = SpellPolish(text)
		}
		pcm, encoded := newQueue(), chan error(nil)
		t0, first := time.Now(), time.Duration(0)
		err = s.Pool.Say(ctx, e, request{Text: text, Lang: q.Language, Voice: v}, func(rate int, b []byte) error {
			if encoded == nil {
				first, encoded = time.Since(t0), make(chan error, 1)
				w.Header().Set(EngineHeader, e.Name)
				if last != nil {
					w.Header().Set("X-TTS-Fallback", strings.ReplaceAll(last.Error(), "\n", " "))
				}
				out := io.Writer(&flusher{w: w, rc: http.NewResponseController(w)})
				if q.StreamFormat == "sse" {
					w.Header().Set("Content-Type", "text/event-stream")
					out = sse{out}
				} else {
					w.Header().Set("Content-Type", f.mime)
				}
				go func() {
					err := encode(ctx, pcm, out, rate, f, q.Speed)
					if err != nil {
						cancel()
					}
					encoded <- err
				}()
			}
			_, err := pcm.Write(b)
			return err
		})
		if encoded == nil { // no audio yet: the next engine may do it
			if err == nil {
				err = errors.New("the engine returned no audio")
			}
			if ctx.Err() != nil {
				return
			}
			fmt.Fprintf(s.Pool.log, "%s: %v\n", e.Name, err)
			last = err
			continue
		}
		if err == nil {
			pcm.close(io.EOF)
		} else {
			pcm.close(err)
		}
		if err := errors.Join(err, <-encoded); err != nil {
			fmt.Fprintf(s.Pool.log, "%s: cut off: %v\n", e.Name, err)
			panic(http.ErrAbortHandler) // the client sees a broken stream, not a short but valid file
		}
		if q.StreamFormat == "sse" {
			_, _ = io.WriteString(&flusher{w: w, rc: http.NewResponseController(w)}, "data: {\"type\":\"speech.audio.done\"}\n\n")
		}
		fmt.Fprintf(s.Pool.log, "%s %s/%s %d characters, first audio %.2fs, done %.2fs\n", e.Name, q.Language, v, len([]rune(q.Input)), first.Seconds(), time.Since(t0).Seconds())
		return
	}
	switch {
	case errors.As(last, new(ErrBlocked)):
		w.Header().Set("Retry-After", "60")
		fail(w, 503, "engine_blocked", "model", last.Error())
	case isRequestError(last):
		fail(w, 500, "synthesis_failed", "input", last.Error())
	default:
		fail(w, 503, "engine_unavailable", "model", last.Error())
	}
}

type flusher struct {
	w  io.Writer
	rc *http.ResponseController
}

func (f *flusher) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

type sse struct{ w io.Writer }

func (s sse) Write(b []byte) (int, error) {
	ev, _ := json.Marshal(map[string]string{"type": "speech.audio.delta", "audio": base64.StdEncoding.EncodeToString(b)})
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", ev); err != nil {
		return 0, err
	}
	return len(b), nil
}
