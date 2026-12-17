package main

import (
	"fmt"
	"sort"
	"strings"
)

const anyCodec = "qualsiasi"

var videoPref = []string{"h264", "vp9", "av1"}
var audioPref = []string{"aac", "opus"}

// heights: risoluzioni disponibili, dalla più alta.
func (v *Video) heights() []int {
	seen := map[int]bool{}
	var hs []int
	for _, f := range v.Formats {
		if f.IsVideo() && !seen[f.Height] {
			seen[f.Height] = true
			hs = append(hs, f.Height)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(hs)))
	return hs
}

func orderFamilies(found map[string]bool, pref []string) []string {
	var out []string
	for _, p := range pref {
		if found[p] {
			out = append(out, p)
		}
	}
	return append(out, anyCodec)
}

func (v *Video) videoCodecs(height int) []string {
	found := map[string]bool{}
	for _, f := range v.Formats {
		if f.IsVideo() && f.Height == height {
			found[f.VCodec] = true
		}
	}
	return orderFamilies(found, videoPref)
}

// Lang è una lingua audio disponibile.
type Lang struct {
	Code     string
	Label    string
	Original bool
}

var langNames = map[string]string{
	"it": "Italiano", "en": "Inglese", "es": "Spagnolo", "fr": "Francese", "de": "Tedesco",
	"pt": "Portoghese", "ja": "Giapponese", "ko": "Coreano", "zh": "Cinese", "ru": "Russo",
	"ar": "Arabo", "hi": "Hindi", "id": "Indonesiano", "tr": "Turco", "pl": "Polacco",
	"nl": "Olandese", "uk": "Ucraino", "vi": "Vietnamita", "th": "Thailandese", "bn": "Bengalese",
	"ta": "Tamil", "te": "Telugu", "ml": "Malayalam", "fil": "Filippino", "ro": "Rumeno",
	"el": "Greco", "sv": "Svedese", "cs": "Ceco", "hu": "Ungherese", "he": "Ebraico",
}

// languages: lingue audio disponibili (l'originale per prima). Vuoto se c'è una sola traccia.
func langBase(code string) string {
	b, _, _ := strings.Cut(code, "-")
	return b
}

func (v *Video) languages() []Lang {
	// quante varianti per lingua base (es. zh-hans, zh-hant)
	variants := map[string]map[string]bool{}
	for _, f := range v.Formats {
		if f.IsAudio() && f.AudioLang != "" {
			b := langBase(f.AudioLang)
			if variants[b] == nil {
				variants[b] = map[string]bool{}
			}
			variants[b][f.AudioLang] = true
		}
	}
	seen := map[string]int{}
	var out []Lang
	for _, f := range v.Formats {
		if !f.IsAudio() || f.AudioLang == "" {
			continue
		}
		if i, ok := seen[f.AudioLang]; ok {
			out[i].Original = out[i].Original || f.AudioDefault
			continue
		}
		label := langNames[langBase(f.AudioLang)]
		if label == "" || len(variants[langBase(f.AudioLang)]) > 1 {
			label = strings.TrimSuffix(strings.TrimSpace(f.AudioName), " original")
			if label == "" {
				label = f.AudioLang
			}
		}
		seen[f.AudioLang] = len(out)
		out = append(out, Lang{Code: f.AudioLang, Label: label, Original: f.AudioDefault})
	}
	if len(out) < 2 {
		return nil
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Original != out[b].Original {
			return out[a].Original
		}
		return out[a].Label < out[b].Label
	})
	for i := range out {
		if out[i].Original {
			out[i].Label += " (originale)"
		}
	}
	return out
}

func audioMatches(f *Format, lang string) bool {
	return f.IsAudio() && (lang == "" || f.AudioLang == "" || f.AudioLang == lang)
}

func (v *Video) audioCodecs(lang string) []string {
	found := map[string]bool{}
	for _, f := range v.Formats {
		if audioMatches(f, lang) {
			found[f.ACodec] = true
		}
	}
	return orderFamilies(found, audioPref)
}

func better(a, b []float64) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// bestVideo: miglior stream per altezza+codec. Preferisce SDR, fps alti, bitrate alto,
// e a parità il codec nell'ordine h264 > vp9 > av1 (per "qualsiasi").
func (v *Video) bestVideo(height int, codec string) *Format {
	var best *Format
	score := func(f *Format) []float64 {
		sdr := 1.0
		if f.HDR {
			sdr = 0
		}
		return []float64{sdr, float64(f.FPS), float64(f.Bitrate)}
	}
	for _, f := range v.Formats {
		if !f.IsVideo() || f.Height != height || (codec != anyCodec && f.VCodec != codec) {
			continue
		}
		if best == nil || better(score(f), score(best)) {
			best = f
		}
	}
	return best
}

// bestAudio: lingua richiesta ("" = originale), non DRC, bitrate più alto.
func (v *Video) bestAudio(codec, lang string) *Format {
	var best *Format
	score := func(f *Format) []float64 {
		def, nodrc := 0.0, 1.0
		if lang == "" && f.AudioDefault {
			def = 1
		}
		if f.DRC {
			nodrc = 0
		}
		return []float64{def, nodrc, float64(f.Bitrate)}
	}
	for _, f := range v.Formats {
		if !audioMatches(f, lang) || (codec != anyCodec && f.ACodec != codec) {
			continue
		}
		if best == nil || better(score(f), score(best)) {
			best = f
		}
	}
	return best
}

// containers: contenitori possibili per la combinazione scelta.
func containersFor(video, audio *Format) []string {
	if video == nil {
		if audio == nil {
			return nil
		}
		if audio.ACodec == "aac" {
			return []string{"m4a", "mka"}
		}
		return []string{"webm", "mka"}
	}
	var out []string
	mp4ok := (video.VCodec == "h264" || video.VCodec == "av1") && video.Ext == "mp4"
	if audio != nil {
		mp4ok = mp4ok && audio.ACodec == "aac" && audio.Ext == "mp4"
	}
	if mp4ok {
		out = append(out, "mp4")
	}
	webmok := video.VCodec == "vp9" || video.VCodec == "av1"
	if audio != nil {
		webmok = webmok && audio.ACodec == "opus"
	}
	if webmok {
		out = append(out, "webm")
	}
	return append(out, "mkv")
}

func humanSize(n int64) string {
	if n <= 0 {
		return "?"
	}
	if n >= 1<<30 {
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func describeVideo(f *Format) string {
	if f == nil {
		return "—"
	}
	s := fmt.Sprintf("%s %dx%d", f.Codecs, f.Width, f.Height)
	if f.FPS > 0 {
		s += fmt.Sprintf(" %dfps", f.FPS)
	}
	if f.HDR {
		s += " HDR"
	}
	return s
}

func describeAudio(f *Format) string {
	if f == nil {
		return "—"
	}
	s := fmt.Sprintf("%s %dk", f.Codecs, f.Bitrate/1000)
	switch f.Channels {
	case 1:
		s += " mono"
	case 2:
		s += " stereo"
	case 6:
		s += " 5.1"
	case 0:
	default:
		s += fmt.Sprintf(" %dch", f.Channels)
	}
	if f.AudioName != "" {
		s += " [" + strings.TrimSpace(f.AudioName) + "]"
	}
	return s
}
