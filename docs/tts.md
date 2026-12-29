# tts — local text to speech

`tts` reads Polish and English aloud with a model that runs on this machine: no account, no cost per
word. It has a CLI, a small TUI and a server with OpenAI's speech endpoint, so programs that can talk to
OpenAI can talk to it.

```sh
tts setup                                 # once: installs the engine (needs uv), downloads the model (~400 MB)
tts say "Cześć! Co dzisiaj robimy?"       # plays it (mpv, ffplay or pw-play)
git log -1 --format=%s | tts say          # from a pipe; --file notes.txt reads a file
tts say -o hello.mp3 -v M1 "Hello there"  # mp3, opus/ogg, aac, flac, wav, pcm; -o - = stdout
tts                                       # TUI: type, ctrl+s speaks, esc stops, F1 help
tts engines                               # engines, voices, what can run now
```

The language is detected per text (`--lang pl|en` overrides). `--speed` takes 0.25 to 4.
ffmpeg is required.

## Server

`tts say` starts `tts serve` in the background when none runs; that one ends after an hour without a
request (`tts stop` ends it now, log: `~/.local/state/tts/serve.log`). To keep it running:
`systemctl --user enable --now tts.service`.

```sh
curl http://127.0.0.1:8177/v1/audio/speech -H 'Content-Type: application/json' \
  -d '{"model":"auto","voice":"alloy","input":"Cześć!"}' -o hi.mp3
```

```python
client = openai.OpenAI(base_url="http://127.0.0.1:8177/v1", api_key="unused")
client.audio.speech.create(model="auto", voice="alloy", input="Cześć!").write_to_file("hi.mp3")
```

| Field | Here |
| --- | --- |
| `model` | `auto`, an engine name, or any OpenAI name (`tts-…`, `gpt-…` = `auto`) |
| `voice` | a voice of the engine, `female`, `male`, or an OpenAI voice name (mapped to a voice of that gender) |
| `response_format` | `mp3` (default), `opus`, `aac`, `flac`, `wav`, `pcm` (24 kHz, 16-bit, mono) |
| `speed`, `stream_format` | as OpenAI: 0.25 to 4; `audio` or `sse` |
| `language` | extension: `pl` or `en`; detected when missing |
| `instructions` | accepted and ignored |

The input limit is 20000 characters. Audio is streamed while it is made. The `X-TTS-Engine` header names
the engine that spoke, `X-TTS-Fallback` says why a preferred one did not. If an engine stops in the
middle, the connection is cut, so a client never takes half a file for a whole one. Also there:
`GET /v1/models`, `GET /v1/audio/voices`, `GET /health`.

The server listens on loopback only and rejects foreign `Host` headers and non-JSON posts, so web pages
cannot use it. Listening on the network requires `api_key`.

## Engines

| Engine | Runs on | Voices | Licence of the weights |
| --- | --- | --- | --- |
| `supertonic` (Supertonic 3) | CPU, about 6x faster than real time | F1–F5, M1–M5 | OpenRAIL-M |

Each engine has its own virtualenv in `~/.local/share/tts/venvs` and runs as a separate process, which
is loaded on the first request and killed when idle.

Supertonic misreads digits in Polish (129,99 became 1299), so Polish dates, times, prices, percentages
and plain numbers are written as words first. Bare numbers stay in the nominative ("w pięć sekund" is
right, "o 5 osobach" is not). Versions and codes such as 1.2.3 or T-0294 are left alone.

`auto` prefers a GPU engine (`gpu_engine`, none ships yet) and falls back to `cpu_engine`. A GPU engine
may run only while the [quiet gate](agentic-autopilot.md) is open and ollama holds no model. Both are
checked before loading and every 2 s after; when that changes, the engine leaves the card at once.
`tts` never stops an ollama model. A GPU engine asked for by name answers 503 instead of falling back.

## Config

`tts config init` writes `~/.config/tts/config.json` (`$TTS_CONFIG`):

| Key | Default | |
| --- | --- | --- |
| `listen` | `127.0.0.1:8177` | |
| `api_key` | | required for a non-loopback `listen` |
| `engine` | `auto` | used when a request names none |
| `gpu_engine`, `cpu_engine` | none, `supertonic` | what `auto` picks from |
| `lang` | `pl` | when the text gives no hint |
| `voice` | | the engine's first voice |
| `gpu_idle`, `cpu_idle` | `3m`, `30m` | unload after this long without a request |
| `player` | | command that plays WAV from stdin |
