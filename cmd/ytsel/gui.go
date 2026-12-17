package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/index.html
var guiPage []byte

// analysis è un video analizzato con il suo stato di selezione (stessa logica della TUI).
type analysis struct {
	mu sync.Mutex
	m  *model
}

type guiServer struct {
	token  string
	outDir string
	defs   Defaults
	ctx    context.Context

	mu       sync.Mutex
	analyses map[string]*analysis
	order    []string // per scartare le analisi più vecchie
	jobs     []*Job   // in ordine di creazione
	nextID   int
	queue    chan *Job
}

// runGUI avvia il server locale e (se richiesto) apre il browser.
func runGUI(listen, outDir string, defs Defaults, openBrowser bool) error {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	g := &guiServer{
		token: hex.EncodeToString(tok), outDir: absOut, defs: defs, ctx: ctx,
		analyses: map[string]*analysis{}, queue: make(chan *Job, 1000),
	}

	ln, err := net.Listen("tcp", listen)
	if err != nil && listen == defaultListen {
		ln, err = net.Listen("tcp", "127.0.0.1:0") // porta occupata: una qualsiasi libera
	}
	if err != nil {
		return err
	}
	loopback := isLoopback(ln.Addr())
	port := ln.Addr().(*net.TCPAddr).Port
	host := "127.0.0.1"
	if !loopback {
		host = "INDIRIZZO-DEL-SERVER"
	}
	url := fmt.Sprintf("http://%s:%d/?t=%s", host, port, g.token)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", g.handleIndex)
	mux.HandleFunc("GET /api/state", g.handleState)
	mux.HandleFunc("GET /api/events", g.handleEvents)
	mux.HandleFunc("POST /api/analyze", g.handleAnalyze)
	mux.HandleFunc("POST /api/select", g.handleSelect)
	mux.HandleFunc("POST /api/download", g.handleDownload)
	mux.HandleFunc("POST /api/cancel", g.handleCancel)
	mux.HandleFunc("POST /api/remove", g.handleRemove)
	srv := &http.Server{Handler: g.guard(mux, loopback), ReadHeaderTimeout: 10 * time.Second}

	go g.worker()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	fmt.Fprintln(os.Stderr, titleStyle.Render("ytsel "+version)+" — interfaccia web")
	fmt.Fprintln(os.Stderr, "Apri: "+selStyle.Render(url))
	fmt.Fprintln(os.Stderr, dimStyle.Render("File salvati in: "+absOut))
	if !loopback {
		fmt.Fprintln(os.Stderr, errStyle.Render("Attenzione: ")+"in ascolto su "+ln.Addr().String()+
			", raggiungibile da altri computer della rete (serve comunque il codice nel link).")
	}
	fmt.Fprintln(os.Stderr, dimStyle.Render("Ctrl+C per chiudere (i download in corso vengono annullati e ripuliti)."))
	if openBrowser {
		openURL(url)
	}

	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	// chiusura: annulla tutto e attende la pulizia dei file temporanei
	g.mu.Lock()
	jobs := append([]*Job(nil), g.jobs...)
	g.mu.Unlock()
	for _, j := range jobs {
		j.Cancel()
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, j := range jobs {
		for !j.Finished() && j.Snapshot().State != StateQueued && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	}
	fmt.Fprintln(os.Stderr, "\nChiuso.")
	return err
}

const defaultListen = "127.0.0.1:8765"

func isLoopback(a net.Addr) bool {
	ta, ok := a.(*net.TCPAddr)
	return ok && ta.IP.IsLoopback()
}

func openURL(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return // server senza interfaccia grafica
		}
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

// guard: richiede il codice segreto e, in locale, un Host locale (contro il DNS rebinding).
func (g *guiServer) guard(next http.Handler, loopback bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopback {
			h, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				h = r.Host
			}
			if h != "127.0.0.1" && h != "localhost" && h != "::1" {
				http.Error(w, "host non consentito", http.StatusForbidden)
				return
			}
		}
		if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("t")), []byte(g.token)) != 1 {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintln(w, "Accesso negato: usa il link completo stampato nel terminale da ytsel.")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (g *guiServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' https://i.ytimg.com; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'")
	w.Write(guiPage)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(v)
}

// ---- selezione (riusa il modello della TUI) ----

type rowJSON struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Opts    []string `json:"opts"`
	Idx     int      `json:"idx"`
	Enabled bool     `json:"enabled"`
}

type selectionJSON struct {
	ID        string    `json:"id"`
	VideoID   string    `json:"videoId"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Duration  int       `json:"duration"`
	Languages int       `json:"languages"`
	Rows      []rowJSON `json:"rows"`
	Video     string    `json:"video,omitempty"`
	VideoSize string    `json:"videoSize,omitempty"`
	Audio     string    `json:"audio,omitempty"`
	AudioSize string    `json:"audioSize,omitempty"`
	Total     string    `json:"total"`
	CanGo     bool      `json:"canDownload"`
	Problem   string    `json:"problem,omitempty"`
}

var rowKeys = []string{rowRes: "res", rowVCodec: "vcodec", rowLang: "lang", rowACodec: "acodec", rowCont: "container"}

func selectionOf(id string, m *model) selectionJSON {
	s := selectionJSON{
		ID: id, VideoID: m.info.ID, Title: m.info.Title, Author: m.info.Author,
		Duration: m.info.Duration, Languages: len(m.langs),
	}
	for i, r := range m.rows {
		opts := r.opts
		if opts == nil {
			opts = []string{}
		}
		s.Rows = append(s.Rows, rowJSON{Key: rowKeys[i], Label: r.label, Opts: opts, Idx: r.idx, Enabled: r.enabled})
	}
	var total int64
	if !m.audioOnly() {
		if m.vf == nil {
			s.Problem = "Nessuno stream video con questa combinazione"
		} else {
			s.Video, s.VideoSize = describeVideo(m.vf), humanSize(m.vf.Size)
			total += m.vf.Size
		}
	}
	if m.af == nil {
		s.Problem = "Nessuno stream audio con questo codec"
	} else {
		s.Audio, s.AudioSize = describeAudio(m.af), humanSize(m.af.Size)
		total += m.af.Size
	}
	s.Total = humanSize(total)
	s.CanGo = m.buildChoice() != nil
	return s
}

func (g *guiServer) handleAnalyze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := readJSON(w, r, &req); err != nil {
		jsonError(w, http.StatusBadRequest, "richiesta non valida")
		return
	}
	vid, err := parseVideoID(req.URL)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := Extract(vid)
	if err != nil {
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	m := newModel(vid, g.defs)
	m.setup(v)

	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	id := hex.EncodeToString(idb)
	g.mu.Lock()
	g.analyses[id] = &analysis{m: &m}
	g.order = append(g.order, id)
	for len(g.order) > 30 { // tiene solo le analisi recenti
		old := g.order[0]
		g.order = g.order[1:]
		if a := g.analyses[old]; a != nil && !g.videoInUse(a.m.info) {
			a.m.info.Close()
		}
		delete(g.analyses, old)
	}
	g.mu.Unlock()
	writeJSON(w, selectionOf(id, &m))
}

// videoInUse: il video ha download non ancora finiti (da chiamare con g.mu bloccato).
func (g *guiServer) videoInUse(v *Video) bool {
	for _, j := range g.jobs {
		if j.Video == v && !j.Finished() {
			return true
		}
	}
	return false
}

func (g *guiServer) getAnalysis(id string) *analysis {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.analyses[id]
}

func (g *guiServer) handleSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID  string `json:"id"`
		Row string `json:"row"`
		Idx int    `json:"idx"`
	}
	if err := readJSON(w, r, &req); err != nil {
		jsonError(w, http.StatusBadRequest, "richiesta non valida")
		return
	}
	a := g.getAnalysis(req.ID)
	if a == nil {
		jsonError(w, http.StatusNotFound, "analisi scaduta: premi di nuovo Analizza")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, k := range rowKeys {
		if k == req.Row {
			row := &a.m.rows[i]
			if row.enabled && req.Idx >= 0 && req.Idx < len(row.opts) {
				row.idx = req.Idx
				a.m.refresh(false)
			}
		}
	}
	writeJSON(w, selectionOf(req.ID, a.m))
}

func (g *guiServer) handleDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSON(w, r, &req); err != nil {
		jsonError(w, http.StatusBadRequest, "richiesta non valida")
		return
	}
	a := g.getAnalysis(req.ID)
	if a == nil {
		jsonError(w, http.StatusNotFound, "analisi scaduta: premi di nuovo Analizza")
		return
	}
	a.mu.Lock()
	c := a.m.buildChoice()
	v := a.m.info
	a.mu.Unlock()
	if c == nil {
		jsonError(w, http.StatusBadRequest, "nessuno stream compatibile con la selezione")
		return
	}
	g.mu.Lock()
	g.nextID++
	j := newJob(g.ctx, g.nextID, v, c, g.outDir)
	for _, o := range g.jobs {
		if o.OutPath == j.OutPath && !o.Finished() {
			g.mu.Unlock()
			jsonError(w, http.StatusConflict, "questo file è già in download")
			return
		}
	}
	g.jobs = append(g.jobs, j)
	g.mu.Unlock()
	g.queue <- j
	writeJSON(w, map[string]int{"job": j.ID})
}

func (g *guiServer) findJob(id int) *Job {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, j := range g.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

func (g *guiServer) handleCancel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Job int `json:"job"`
	}
	if err := readJSON(w, r, &req); err != nil {
		jsonError(w, http.StatusBadRequest, "richiesta non valida")
		return
	}
	j := g.findJob(req.Job)
	if j == nil {
		jsonError(w, http.StatusNotFound, "download non trovato")
		return
	}
	j.Cancel()
	writeJSON(w, map[string]bool{"ok": true})
}

// handleRemove toglie dalla lista un download finito (il file scaricato resta).
func (g *guiServer) handleRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Job int `json:"job"`
	}
	if err := readJSON(w, r, &req); err != nil {
		jsonError(w, http.StatusBadRequest, "richiesta non valida")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, j := range g.jobs {
		if j.ID == req.Job {
			if !j.Finished() {
				jsonError(w, http.StatusConflict, "il download è ancora in corso: annullalo prima")
				return
			}
			g.jobs = append(g.jobs[:i], g.jobs[i+1:]...)
			break
		}
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// worker esegue i download uno alla volta, nell'ordine in cui sono stati chiesti.
func (g *guiServer) worker() {
	for {
		select {
		case <-g.ctx.Done():
			return
		case j := <-g.queue:
			_ = j.Run()
		}
	}
}

type stateJSON struct {
	Version string        `json:"version"`
	OutDir  string        `json:"outDir"`
	Jobs    []JobSnapshot `json:"jobs"`
}

func (g *guiServer) snapshot() stateJSON {
	g.mu.Lock()
	jobs := append([]*Job(nil), g.jobs...)
	g.mu.Unlock()
	s := stateJSON{Version: version, OutDir: g.outDir, Jobs: []JobSnapshot{}}
	for i := len(jobs) - 1; i >= 0; i-- { // più recenti in alto
		s.Jobs = append(s.Jobs, jobs[i].Snapshot())
	}
	return s
}

func (g *guiServer) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, g.snapshot())
}

// handleEvents invia lo stato dei download in tempo reale (Server-Sent Events).
func (g *guiServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming non supportato", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	last := ""
	for {
		b, _ := json.Marshal(g.snapshot())
		if s := string(b); s != last {
			last = s
			fmt.Fprintf(w, "data: %s\n\n", strings.ReplaceAll(s, "\n", ""))
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-g.ctx.Done():
			return
		case <-tick.C:
		}
	}
}
