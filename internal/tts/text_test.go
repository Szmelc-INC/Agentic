package tts

import "testing"

func TestSpellPolish(t *testing.T) {
	for in, want := range map[string]string{
		"Spotkanie jest 14 marca 2027 roku o 17:30, a bilet kosztuje 129,99 zł, czyli około 15% mniej.": "Spotkanie jest czternastego marca dwa tysiące dwudziestego siódmego roku o siedemnastej trzydzieści, a bilet kosztuje sto dwadzieścia dziewięć złotych dziewięćdziesiąt dziewięć groszy, czyli około piętnaście procent mniej.",
		"Jest 8:05.":              "Jest ósma zero pięć.",
		"o 2:00":                  "o drugiej",
		"o 3:00 i o 21:15":        "o trzeciej i o dwudziestej pierwszej piętnaście",
		"2 maja, 23 lipca":        "drugiego maja, dwudziestego trzeciego lipca",
		"w 1999 r.":               "w tysiąc dziewięćset dziewięćdziesiątego dziewiątego roku.",
		"w 1999 r. było":          "w tysiąc dziewięćset dziewięćdziesiątego dziewiątego roku było",
		"1 zł, 2 zł i 12 zł":      "jeden złoty, dwa złote i dwanaście złotych",
		"mam 3 koty i 1 000 psów": "mam trzy koty i tysiąc psów",
		"2,5% i 0,05":             "dwa przecinek pięć procent i zero przecinek zero pięć",
		"1 2 3.":                  "jeden dwa trzy.",
		"w 5 sekund":              "w pięć sekund",
		"wersja 1.2.3, T-0294, qwen3.8:27b, 192.168.1.10, 007": "wersja 1.2.3, T-0294, qwen3.8:27b, 192.168.1.10, 007",
		"5 złych psów": "pięć złych psów",
		"2100000":      "dwa miliony sto tysięcy",
	} {
		if got := SpellPolish(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestDetectLang(t *testing.T) {
	for in, want := range map[string]string{
		"Cześć! Co dzisiaj robimy?": "pl", "Hey! What are we building today?": "en",
		"Serio? To jest dobre": "pl", "OK": "def", "The build is done": "en", "Kraków is a city in the south": "en",
	} {
		if got := DetectLang(in, "def"); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
}
