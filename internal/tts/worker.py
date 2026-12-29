"""Speech worker of `tts serve`: one engine per process, killed by the server to free the memory.

worker.py ENGINE. Requests: one JSON object per line on stdin {"text", "lang", "voice"}.
Replies on the original stdout as frames: 1 byte kind, uint32 LE length, payload.
  R ready {"rate"}   A audio, s16le mono   E end of this request   X error text (the request failed, the worker lives)
"""
import json, os, re, struct, sys

wire = os.fdopen(os.dup(1), "wb", buffering=0)
os.dup2(2, 1)  # whatever a library prints goes to the log, never into the audio


def send(kind, payload=b""):
    data = memoryview(kind + struct.pack("<I", len(payload)) + payload)
    while data:
        data = data[wire.write(data):]


def pcm(samples):
    import numpy as np
    a = np.asarray(samples, dtype=np.float32).reshape(-1)
    return (np.clip(a, -1, 1) * 32767).astype("<i2").tobytes()


def sentences(text, least=40, first=90):
    """Sentences; short ones join the next for natural prosody. The first piece stays short: it decides the latency."""
    out = []
    for s in (p.strip() for p in re.split(r"(?<=[.!?…])\s+|\n+", text) if p.strip()):
        if not out and len(s) > first:
            m = re.search(r"(?<=[,;:–—])\s", s[25:])
            if m and len(s) - 25 - m.end() > 15:
                out += [s[:25 + m.start()], s[25 + m.end():]]
                continue
        if len(out) > 1 and len(out[-1]) < least:
            out[-1] += " " + s
        else:
            out.append(s)
    return out


def supertonic():
    from supertonic import TTS
    m = TTS(auto_download=True)
    styles = {}

    def gen(text, lang, voice):
        if voice not in styles:
            styles[voice] = m.get_voice_style(voice_name=voice)
        parts = sentences(text)
        for i, s in enumerate(parts):
            if i:
                yield [0.0] * int(m.sample_rate * 0.15)
            yield m.synthesize(s, voice_style=styles[voice], lang=lang)[0]
    return m.sample_rate, gen


ENGINES = {"supertonic": supertonic}


def main():
    try:
        rate, gen = ENGINES[sys.argv[1]]()
    except Exception as e:
        send(b"X", f"{type(e).__name__}: {e}".encode())
        raise
    send(b"R", json.dumps({"rate": rate}).encode())
    for line in sys.stdin:
        try:
            q = json.loads(line)
            for chunk in gen(q["text"], q["lang"], q["voice"]):
                send(b"A", pcm(chunk))
            send(b"E")
        except BrokenPipeError:
            return
        except Exception as e:
            print(f"{type(e).__name__}: {e}", file=sys.stderr, flush=True)
            send(b"X", f"{type(e).__name__}: {e}".encode())


def self_test():
    assert sentences("Cześć! Co robimy?") == ["Cześć!", "Co robimy?"]
    assert sentences("A b. C d. E f. " + "x" * 50 + ".") == ["A b.", "C d. E f. " + "x" * 50 + "."]
    long = "Spotkanie jest czternastego marca o siedemnastej, a bilet kosztuje sto dwadzieścia dziewięć złotych, czyli mniej."
    assert sentences(long)[0].endswith("siedemnastej,") and " ".join(sentences(long)) == long
    assert sentences(" \n ") == []


if __name__ == "__main__":
    if sys.argv[1:] == ["--self-test"]:
        sys.exit(self_test())
    main()
