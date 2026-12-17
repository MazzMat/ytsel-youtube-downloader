package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Stati di un download.
const (
	StateQueued   = "in coda"
	StateSolving  = "risolvo challenge JS"
	StateDownload = "download"
	StateMuxing   = "unione audio/video"
	StateDone     = "completato"
	StateExists   = "già presente"
	StateError    = "errore"
	StateCanceled = "annullato"
)

// Job è un download: attesa delle challenge JS, download degli stream e merge.
// Annullandolo si interrompe qualunque fase e i file temporanei vengono rimossi.
type Job struct {
	ID      int
	Video   *Video
	Choice  *Choice
	OutPath string

	formats  []*Format
	counters []*progressCounter
	ctx      context.Context
	cancel   context.CancelFunc

	mu      sync.Mutex
	state   string
	err     error
	started time.Time
	ended   time.Time
}

func newJob(parent context.Context, id int, v *Video, c *Choice, outDir string) *Job {
	ctx, cancel := context.WithCancel(parent)
	j := &Job{ID: id, Video: v, Choice: c, ctx: ctx, cancel: cancel, state: StateQueued}
	j.formats = []*Format{c.Audio}
	if c.Video != nil {
		j.formats = []*Format{c.Video, c.Audio}
	}
	for _, f := range j.formats {
		j.counters = append(j.counters, &progressCounter{total: f.Size})
	}
	j.OutPath = filepath.Join(outDir, sanitize(v.Title)+" ["+v.ID+"]."+c.Container)
	return j
}

func (j *Job) setState(s string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state = s
	if s == StateDownload {
		j.started = time.Now()
	}
}

// Cancel annulla il download (anche se non è ancora partito).
func (j *Job) Cancel() {
	j.cancel()
	j.mu.Lock()
	if j.state == StateQueued { // non ancora avviato: è già annullato
		j.state, j.ended = StateCanceled, time.Now()
	}
	j.mu.Unlock()
}

// Finished dice se il job è in uno stato finale.
func (j *Job) Finished() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch j.state {
	case StateDone, StateExists, StateError, StateCanceled:
		return true
	}
	return false
}

// Run esegue il download fino alla fine. Restituisce context.Canceled se annullato.
func (j *Job) Run() (err error) {
	defer func() {
		j.mu.Lock()
		j.ended = time.Now()
		switch {
		case err == nil:
		case errors.Is(err, context.Canceled):
			j.state = StateCanceled
		default:
			j.state, j.err = StateError, err
		}
		j.mu.Unlock()
	}()
	if err := j.ctx.Err(); err != nil || j.Finished() {
		return context.Canceled
	}
	if _, err := os.Stat(j.OutPath); err == nil {
		j.setState(StateExists)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(j.OutPath), 0o755); err != nil {
		return err
	}

	// 1) challenge JS (risolte in background da Extract)
	j.setState(StateSolving)
	if err := j.Video.WaitSolved(j.ctx); err != nil {
		return err
	}
	for _, f := range j.formats {
		if f.URL == "" {
			return fmt.Errorf("impossibile ottenere l'URL dello stream %d", f.Itag)
		}
	}

	// 2) download in parallelo; al primo errore si fermano tutti
	base := j.OutPath[:len(j.OutPath)-len(filepath.Ext(j.OutPath))]
	parts := make([]string, len(j.formats))
	tmpOut := j.OutPath + ".part"
	defer func() {
		for _, p := range parts {
			if p != "" {
				os.Remove(p)
			}
		}
		if err != nil {
			os.Remove(tmpOut)
		}
	}()
	j.setState(StateDownload)
	dctx, dcancel := context.WithCancel(j.ctx)
	defer dcancel()
	errs := make([]error, len(j.formats))
	var wg sync.WaitGroup
	for i, f := range j.formats {
		parts[i] = fmt.Sprintf("%s.f%d.%s.part", base, f.Itag, f.Ext)
		wg.Add(1)
		go func(i int, f *Format) {
			defer wg.Done()
			if errs[i] = downloadFormat(dctx, f, parts[i], j.counters[i]); errs[i] != nil {
				dcancel()
			}
		}(i, f)
	}
	wg.Wait()
	if err := j.ctx.Err(); err != nil {
		return err
	}
	for _, e := range errs {
		if e != nil && !errors.Is(e, context.Canceled) {
			return e
		}
	}

	// 3) merge
	j.setState(StateMuxing)
	var tracks []*Track
	for i, f := range j.formats {
		t, err := openTrack(parts[i], f.Ext, f.VCodec+f.ACodec, f.IsVideo())
		if err != nil {
			return err
		}
		tracks = append(tracks, t)
	}
	switch j.Choice.Container {
	case "mp4", "m4a":
		err = writeMP4(j.ctx, tmpOut, tracks)
	case "webm":
		err = writeMKV(j.ctx, tmpOut, tracks, true)
	default:
		err = writeMKV(j.ctx, tmpOut, tracks, false)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("unione stream: %w", err)
	}
	if err := os.Rename(tmpOut, j.OutPath); err != nil {
		return err
	}
	j.setState(StateDone)
	return nil
}

// JobPart è l'avanzamento di uno stream.
type JobPart struct {
	Name string `json:"name"`
	Pct  int    `json:"pct"`
}

// JobSnapshot è lo stato di un job in un istante (usato da CLI e GUI).
type JobSnapshot struct {
	ID       int       `json:"id"`
	Title    string    `json:"title"`
	File     string    `json:"file"`
	State    string    `json:"state"`
	Error    string    `json:"error,omitempty"`
	Done     int64     `json:"done"`
	Total    int64     `json:"total"`
	Parts    []JobPart `json:"parts"`
	Speed    float64   `json:"speed"` // byte/s
	ETA      int       `json:"eta"`   // secondi, -1 se ignoto
	Finished bool      `json:"finished"`
}

func (j *Job) Snapshot() JobSnapshot {
	j.mu.Lock()
	state, err, started, ended := j.state, j.err, j.started, j.ended
	j.mu.Unlock()
	s := JobSnapshot{ID: j.ID, Title: j.Video.Title, File: filepath.Base(j.OutPath), State: state, ETA: -1}
	if err != nil {
		s.Error = err.Error()
	}
	for i, c := range j.counters {
		d := c.done.Load()
		s.Done += d
		s.Total += c.total
		name := "Audio"
		if j.formats[i].IsVideo() {
			name = "Video"
		}
		s.Parts = append(s.Parts, JobPart{Name: name, Pct: int(d * 100 / max(c.total, 1))})
	}
	if !started.IsZero() {
		end := ended
		if end.IsZero() {
			end = time.Now()
		}
		if el := end.Sub(started).Seconds(); el > 0.2 {
			s.Speed = float64(s.Done) / el
		}
		if s.Speed > 0 && s.Done < s.Total && state == StateDownload {
			s.ETA = int(float64(s.Total-s.Done) / s.Speed)
		}
	}
	switch state {
	case StateDone, StateExists, StateError, StateCanceled:
		s.Finished = true
	}
	return s
}
