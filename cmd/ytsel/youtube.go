package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Configurazione del client InnerTube "tv_samsung", lo stesso usato di default da yt-dlp
// (non richiede PO token; serve solo risolvere la challenge "n" col player JS).
const (
	tvClientName    = "TVHTML5"
	tvClientVersion = "5.20260707"
	tvClientNameID  = "7"
	tvUA            = "Mozilla/5.0 (SMART-TV; Linux; Tizen 2.4.0) AppleWebKit/538.1 (KHTML, like Gecko) Version/2.4.0 TV Safari/538.1"
	webUA           = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
)

// Format è uno stream adattivo (solo video o solo audio) offerto da YouTube.
type Format struct {
	Itag          int
	Ext           string // mp4 | webm
	Codecs        string // es. avc1.64002A
	VCodec        string // famiglia: h264, vp9, av1 ("" se audio)
	ACodec        string // famiglia: aac, opus ("" se video)
	Width, Height int
	FPS           int
	Bitrate       int
	Size          int64
	HDR           bool
	Channels      int
	SampleRate    int
	DRC           bool
	AudioName     string // nome della traccia audio (es. "Italian")
	AudioLang     string // codice lingua (es. "it"), "" se traccia unica
	AudioDefault  bool   // traccia originale
	URL           string // URL definitivo (dopo la risoluzione delle challenge)

	rawURL string
	n      string
	sig    string
	sp     string
}

func (f *Format) IsVideo() bool { return f.VCodec != "" }
func (f *Format) IsAudio() bool { return f.ACodec != "" }

type Video struct {
	ID       string
	Title    string
	Author   string
	Duration int
	Formats  []*Format

	playerJS    string
	solveDone   chan struct{} // chiuso quando la risoluzione delle challenge è finita
	solveErr    error
	cancelSolve context.CancelFunc
}

type Session struct {
	hc *http.Client
}

func newSession() *Session {
	jar, _ := cookiejar.New(nil)
	yu, _ := url.Parse("https://www.youtube.com")
	jar.SetCookies(yu, []*http.Cookie{
		{Name: "PREF", Value: "hl=en&tz=UTC", Domain: ".youtube.com", Path: "/"},
		{Name: "SOCS", Value: "CAI", Domain: ".youtube.com", Path: "/", Secure: true},
	})
	return &Session{hc: &http.Client{Jar: jar, Timeout: 60 * time.Second}}
}

func (s *Session) get(u, ua string) (string, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := s.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d da %s", resp.StatusCode, u)
	}
	return string(b), nil
}

var (
	reVideoID  = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	reVisitor  = regexp.MustCompile(`"VISITOR_DATA":"([^"]+)"`)
	rePlayerJS = regexp.MustCompile(`"(?:PLAYER_JS_URL|jsUrl)":"(/s/player/[^"]+)"`)
	rePlayerID = regexp.MustCompile(`/s/player/([0-9a-fA-F]{8,})/`)
	reSTS      = regexp.MustCompile(`(?:signatureTimestamp|sts)\s*:\s*([0-9]{5,8})`)
	reOGTitle  = regexp.MustCompile(`<meta property="og:title" content="([^"]*)"`)
	reAuthor   = regexp.MustCompile(`<link itemprop="name" content="([^"]*)"`)
)

// parseVideoID accetta URL nei vari formati (watch, youtu.be, shorts, live, embed) o l'ID nudo.
func parseVideoID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if reVideoID.MatchString(s) {
		return s, nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("URL non valido: %s", s)
	}
	if v := u.Query().Get("v"); reVideoID.MatchString(v) {
		return v, nil
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	host := strings.TrimPrefix(u.Hostname(), "www.")
	if host == "youtu.be" && len(parts) > 0 && reVideoID.MatchString(parts[0]) {
		return parts[0], nil
	}
	if len(parts) >= 2 {
		switch parts[0] {
		case "shorts", "live", "embed", "v", "e":
			if reVideoID.MatchString(parts[1]) {
				return parts[1], nil
			}
		}
	}
	return "", fmt.Errorf("non trovo l'ID del video in: %s", s)
}

// Extract recupera le informazioni del video e avvia in background la risoluzione delle challenge JS.
func Extract(videoID string) (*Video, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		v, err := newSession().extract(videoID)
		if err == nil {
			return v, nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "bot") {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	return nil, lastErr
}

func (s *Session) extract(videoID string) (*Video, error) {
	page, err := s.get("https://www.youtube.com/watch?v="+videoID+"&bpctr=9999999999&has_verified=1", webUA)
	if err != nil {
		return nil, err
	}
	var visitor string
	if m := reVisitor.FindStringSubmatch(page); m != nil {
		visitor = m[1]
	}
	m := rePlayerJS.FindStringSubmatch(page)
	if m == nil {
		return nil, fmt.Errorf("URL del player JS non trovato nella pagina")
	}
	pm := rePlayerID.FindStringSubmatch(m[1])
	if pm == nil {
		return nil, fmt.Errorf("ID del player non riconosciuto: %s", m[1])
	}
	playerID := pm[1]
	// come yt-dlp: config del client TV (imposta i cookie di sessione)
	_, _ = s.get("https://www.youtube.com/tv", tvUA)

	// variante del player usata da yt-dlp: "tcl" per STS a 8 cifre, "tv" altrimenti
	player, err := s.get("https://www.youtube.com/s/player/"+playerID+"/player_ias_tcl.vflset/en_US/base.js", webUA)
	sts := ""
	if err == nil {
		if sm := reSTS.FindStringSubmatch(player); sm != nil {
			sts = sm[1]
		}
	}
	if len(sts) != 8 {
		player, err = s.get("https://www.youtube.com/s/player/"+playerID+"/tv-player-ias.vflset/tv-player-ias.js", webUA)
		if err != nil {
			return nil, fmt.Errorf("download player JS: %w", err)
		}
		if sm := reSTS.FindStringSubmatch(player); sm != nil {
			sts = sm[1]
		}
	}
	stsN, _ := strconv.Atoi(sts)

	pr, err := s.playerRequest(videoID, visitor, stsN)
	if err != nil {
		return nil, err
	}
	if pr.PlayabilityStatus.Status != "OK" {
		reason := pr.PlayabilityStatus.Reason
		if reason == "" {
			reason = pr.PlayabilityStatus.Status
		}
		return nil, fmt.Errorf("YouTube: %s", reason)
	}

	v := &Video{
		ID:        videoID,
		Title:     pr.VideoDetails.Title,
		Author:    pr.VideoDetails.Author,
		playerJS:  player,
		solveDone: make(chan struct{}),
	}
	if v.Title == "" {
		if m := reOGTitle.FindStringSubmatch(page); m != nil {
			v.Title = html.UnescapeString(m[1])
		}
	}
	if v.Author == "" {
		if m := reAuthor.FindStringSubmatch(page); m != nil {
			v.Author = html.UnescapeString(m[1])
		}
	}
	v.Duration, _ = strconv.Atoi(pr.VideoDetails.LengthSeconds)
	for _, af := range pr.StreamingData.AdaptiveFormats {
		if f := convertFormat(af); f != nil {
			v.Formats = append(v.Formats, f)
		}
	}
	if len(v.Formats) == 0 {
		return nil, fmt.Errorf("nessuno stream scaricabile (video live, privato o protetto?)")
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.cancelSolve = cancel
	go func() {
		v.solveErr = v.solveChallenges(ctx)
		cancel()
		close(v.solveDone)
	}()
	return v, nil
}

type playerResponse struct {
	PlayabilityStatus struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"playabilityStatus"`
	VideoDetails struct {
		Title         string `json:"title"`
		Author        string `json:"author"`
		LengthSeconds string `json:"lengthSeconds"`
	} `json:"videoDetails"`
	StreamingData struct {
		AdaptiveFormats []apiFormat `json:"adaptiveFormats"`
	} `json:"streamingData"`
}

type apiFormat struct {
	Itag            int    `json:"itag"`
	URL             string `json:"url"`
	SignatureCipher string `json:"signatureCipher"`
	MimeType        string `json:"mimeType"`
	Bitrate         int    `json:"bitrate"`
	AverageBitrate  int    `json:"averageBitrate"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	FPS             int    `json:"fps"`
	ContentLength   string `json:"contentLength"`
	QualityLabel    string `json:"qualityLabel"`
	AudioChannels   int    `json:"audioChannels"`
	AudioSampleRate string `json:"audioSampleRate"`
	IsDrc           bool   `json:"isDrc"`
	ColorInfo       struct {
		TransferCharacteristics string `json:"transferCharacteristics"`
	} `json:"colorInfo"`
	AudioTrack *struct {
		DisplayName    string `json:"displayName"`
		ID             string `json:"id"`
		AudioIsDefault bool   `json:"audioIsDefault"`
	} `json:"audioTrack"`
}

func (s *Session) playerRequest(videoID, visitor string, sts int) (*playerResponse, error) {
	client := map[string]any{
		"clientName": tvClientName, "clientVersion": tvClientVersion,
		"deviceMake": "Samsung", "deviceModel": "UKS9800", "userAgent": tvUA,
		"osName": "Tizen", "osVersion": "2.4.0",
		"hl": "en", "timeZone": "UTC", "utcOffsetMinutes": 0,
	}
	if visitor != "" {
		client["visitorData"] = visitor
	}
	cpc := map[string]any{"html5Preference": "HTML5_PREF_WANTS"}
	if sts > 0 {
		cpc["signatureTimestamp"] = sts
	}
	body, _ := json.Marshal(map[string]any{
		"context":         map[string]any{"client": client},
		"videoId":         videoID,
		"playbackContext": map[string]any{"contentPlaybackContext": cpc},
		"contentCheckOk":  true,
		"racyCheckOk":     true,
	})
	req, _ := http.NewRequest("POST", "https://www.youtube.com/youtubei/v1/player?prettyPrint=false", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", tvUA)
	req.Header.Set("X-YouTube-Client-Name", tvClientNameID)
	req.Header.Set("X-YouTube-Client-Version", tvClientVersion)
	req.Header.Set("Origin", "https://www.youtube.com")
	if visitor != "" {
		req.Header.Set("X-Goog-Visitor-Id", visitor)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("richiesta player: HTTP %d", resp.StatusCode)
	}
	var pr playerResponse
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

func convertFormat(af apiFormat) *Format {
	// mimeType: video/mp4; codecs="avc1.64002A"
	mt, params, _ := strings.Cut(af.MimeType, ";")
	kind, ext, _ := strings.Cut(strings.TrimSpace(mt), "/")
	codecs := ""
	if _, c, ok := strings.Cut(params, `codecs="`); ok {
		codecs, _, _ = strings.Cut(c, `"`)
	}
	size, _ := strconv.ParseInt(af.ContentLength, 10, 64)
	if size <= 0 || (ext != "mp4" && ext != "webm") {
		return nil
	}
	f := &Format{
		Itag: af.Itag, Ext: ext, Codecs: codecs, Size: size,
		Width: af.Width, Height: af.Height, FPS: af.FPS,
		Bitrate: af.AverageBitrate, Channels: af.AudioChannels, DRC: af.IsDrc,
	}
	if f.Bitrate == 0 {
		f.Bitrate = af.Bitrate
	}
	f.SampleRate, _ = strconv.Atoi(af.AudioSampleRate)
	c := strings.ToLower(codecs)
	switch kind {
	case "video":
		switch {
		case strings.HasPrefix(c, "avc1"):
			f.VCodec = "h264"
		case strings.HasPrefix(c, "vp9"), strings.HasPrefix(c, "vp09"):
			f.VCodec = "vp9"
		case strings.HasPrefix(c, "av01"):
			f.VCodec = "av1"
		default:
			return nil
		}
		tc := af.ColorInfo.TransferCharacteristics
		f.HDR = strings.Contains(tc, "SMPTEST2084") || strings.Contains(tc, "ARIB_STD_B67") || strings.Contains(af.QualityLabel, "HDR")
	case "audio":
		switch {
		case strings.HasPrefix(c, "mp4a"):
			f.ACodec = "aac"
		case c == "opus":
			f.ACodec = "opus"
		default:
			return nil // ac-3, ec-3, iamf...: non supportati
		}
		if af.AudioTrack != nil {
			f.AudioName = af.AudioTrack.DisplayName
			lang, _, _ := strings.Cut(af.AudioTrack.ID, ".") // es. "it.4", "en-US.4", "zh-Hans.4"
			f.AudioLang = strings.ToLower(lang)
			f.AudioDefault = af.AudioTrack.AudioIsDefault
		} else {
			f.AudioDefault = true
		}
	default:
		return nil
	}

	if af.URL != "" {
		f.rawURL = af.URL
	} else {
		q, err := url.ParseQuery(af.SignatureCipher)
		if err != nil || q.Get("url") == "" || q.Get("s") == "" {
			return nil
		}
		f.rawURL, f.sig, f.sp = q.Get("url"), q.Get("s"), q.Get("sp")
		if f.sp == "" {
			f.sp = "signature"
		}
	}
	if u, err := url.Parse(f.rawURL); err == nil {
		f.n = u.Query().Get("n")
	}
	if f.n == "" && f.sig == "" {
		f.URL = f.rawURL
	}
	return f
}

// Solved dice se la risoluzione delle challenge (avviata in background da Extract) è finita.
func (v *Video) Solved() bool {
	select {
	case <-v.solveDone:
		return true
	default:
		return false
	}
}

// WaitSolved attende la risoluzione delle challenge, o l'annullamento di ctx.
// La risoluzione è condivisa tra i download dello stesso video: annullare un'attesa
// non la interrompe (per quello c'è Close).
func (v *Video) WaitSolved(ctx context.Context) error {
	select {
	case <-v.solveDone:
		return v.solveErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close interrompe la risoluzione delle challenge se è ancora in corso.
func (v *Video) Close() { v.cancelSolve() }

func (v *Video) solveChallenges(ctx context.Context) error {
	var ns, ss []string
	seenN, seenS := map[string]bool{}, map[string]bool{}
	for _, f := range v.Formats {
		if f.n != "" && !seenN[f.n] {
			seenN[f.n] = true
			ns = append(ns, f.n)
		}
		if f.sig != "" && !seenS[f.sig] {
			seenS[f.sig] = true
			ss = append(ss, f.sig)
		}
	}
	if len(ns) == 0 && len(ss) == 0 {
		return nil
	}
	nRes, sRes, err := solveJS(ctx, v.playerJS, ns, ss)
	v.playerJS = "" // libera memoria
	if err != nil {
		return err
	}
	for _, f := range v.Formats {
		u, err := url.Parse(f.rawURL)
		if err != nil {
			continue
		}
		q := u.Query()
		if f.n != "" {
			r, ok := nRes[f.n]
			if !ok {
				continue
			}
			q.Set("n", r)
		}
		if f.sig != "" {
			r, ok := sRes[f.sig]
			if !ok {
				continue
			}
			q.Set(f.sp, r)
		}
		u.RawQuery = q.Encode()
		f.URL = u.String()
	}
	return nil
}
