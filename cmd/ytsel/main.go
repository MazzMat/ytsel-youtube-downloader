package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	_ "golang.org/x/crypto/x509roots/fallback"
	"golang.org/x/term"
)

var version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `ytsel %s — scarica video YouTube scegliendo risoluzione/codec da tastiera.
Un solo eseguibile, nessuna dipendenza, nessun file installato.

Uso:
  ytsel [opzioni] URL

Opzioni:
`, version)
	flag.PrintDefaults()
	fmt.Fprint(os.Stderr, `
Default: 1080p, h264, aac, mp4, audio in italiano se disponibile
(modificabili coi flag o nella TUI).

Esempi:
  ytsel https://youtu.be/xxxx
  ytsel -y -o ~/video https://youtu.be/xxxx
  ytsel -res 2160 -vcodec vp9 -format mkv https://youtu.be/xxxx
`)
}

func main() {
	outDir := flag.String("o", ".", "cartella di destinazione")
	yes := flag.Bool("y", false, "nessuna TUI: scarica subito con i default")
	height := flag.Int("res", 1080, "risoluzione di default (altezza: 720, 1080, 2160...)")
	vcodec := flag.String("vcodec", "h264", "codec video di default: h264, vp9, av1")
	acodec := flag.String("acodec", "aac", "codec audio di default: aac, opus")
	lang := flag.String("lang", "it", "lingua audio di default se il video ne ha più di una (it, en, es...; se manca usa l'originale)")
	container := flag.String("format", "mp4", "contenitore di default: mp4, mkv, webm")
	list := flag.Bool("list", false, "elenca gli stream disponibili ed esci")
	showVer := flag.Bool("version", false, "mostra la versione")
	flag.Usage = usage
	flag.Parse()

	if *showVer {
		fmt.Println("ytsel", version)
		return
	}
	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))

	rawURL := flag.Arg(0)
	if rawURL == "" {
		if !interactive {
			usage()
			os.Exit(2)
		}
		fmt.Print("URL del video: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		rawURL = strings.TrimSpace(line)
		if rawURL == "" {
			os.Exit(1)
		}
	}
	videoID, err := parseVideoID(rawURL)
	if err != nil {
		fatal(err)
	}

	defs := Defaults{Height: *height, VCodec: *vcodec, ACodec: *acodec, Lang: strings.ToLower(*lang), Container: *container}
	var choice *Choice
	var video *Video

	if *list {
		v, err := Extract(videoID)
		if err != nil {
			fatal(err)
		}
		fmt.Println(v.Title)
		for _, f := range v.Formats {
			if f.IsVideo() {
				fmt.Printf("  %4d  video  %-5s %s  %s\n", f.Itag, f.Ext, describeVideo(f), humanSize(f.Size))
			} else {
				drc := ""
				if f.DRC {
					drc = " DRC"
				}
				fmt.Printf("  %4d  audio  %-5s %s%s lang=%s  %s\n", f.Itag, f.Ext, describeAudio(f), drc, f.AudioLang, humanSize(f.Size))
			}
		}
		return
	}

	if *yes || !interactive {
		fmt.Fprintln(os.Stderr, "Recupero informazioni sul video...")
		v, err := Extract(videoID)
		if err != nil {
			fatal(err)
		}
		m := newModel(videoID, defs)
		m.setup(v)
		video, choice = v, m.buildChoice()
		if choice == nil {
			fatal(fmt.Errorf("nessuno stream compatibile con i default"))
		}
	} else {
		res, err := tea.NewProgram(newModel(videoID, defs)).Run()
		if err != nil {
			fatal(err)
		}
		fm := res.(model)
		if fm.err != nil {
			fatal(fm.err)
		}
		if fm.choice == nil {
			return // uscita dall'utente
		}
		video, choice = fm.info, fm.choice
	}

	fmt.Fprintln(os.Stderr, titleStyle.Render(video.Title))
	if choice.Video != nil {
		fmt.Fprintf(os.Stderr, "Video: %s  %s\n", describeVideo(choice.Video), humanSize(choice.Video.Size))
	}
	fmt.Fprintf(os.Stderr, "Audio: %s  %s\n", describeAudio(choice.Audio), humanSize(choice.Audio.Size))

	if err := run(video, choice, *outDir); err != nil {
		fatal(err)
	}
}

func run(v *Video, c *Choice, outDir string) error {
	// le challenge JS vengono risolte in background mentre si sceglie il formato
	var solveErr error
	select {
	case solveErr = <-v.solved:
		v.solved <- solveErr
	default:
		fmt.Fprint(os.Stderr, dimStyle.Render("Risolvo la challenge JS di YouTube..."))
		start := time.Now()
		solveErr = v.WaitSolved()
		fmt.Fprintf(os.Stderr, dimStyle.Render(" %.0fs")+"\n", time.Since(start).Seconds())
	}
	if solveErr != nil {
		return solveErr
	}
	formats := []*Format{c.Audio}
	if c.Video != nil {
		formats = []*Format{c.Video, c.Audio}
	}
	for _, f := range formats {
		if f.URL == "" {
			return fmt.Errorf("impossibile ottenere l'URL dello stream %d", f.Itag)
		}
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(outDir, sanitize(v.Title)+" ["+v.ID+"]")
	outPath := base + "." + c.Container
	if _, err := os.Stat(outPath); err == nil {
		fmt.Fprintf(os.Stderr, "Il file esiste già: %s\n", outPath)
		return nil
	}

	// download in parallelo
	parts := make([]string, len(formats))
	counters := make([]*progressCounter, len(formats))
	errs := make([]error, len(formats))
	var wg sync.WaitGroup
	for i, f := range formats {
		parts[i] = fmt.Sprintf("%s.f%d.%s.part", base, f.Itag, f.Ext)
		counters[i] = &progressCounter{total: f.Size}
		wg.Add(1)
		go func(i int, f *Format) {
			defer wg.Done()
			errs[i] = downloadFormat(f, parts[i], counters[i])
		}(i, f)
	}
	cleanup := func() {
		for _, p := range parts {
			os.Remove(p)
		}
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	showProgress(formats, counters, done)
	for _, err := range errs {
		if err != nil {
			cleanup()
			return err
		}
	}

	// mux
	fmt.Fprint(os.Stderr, "Unisco audio e video... ")
	var tracks []*Track
	for i, f := range formats {
		t, err := openTrack(parts[i], f.Ext, f.VCodec+f.ACodec, f.IsVideo())
		if err != nil {
			cleanup()
			return err
		}
		tracks = append(tracks, t)
	}
	tmpOut := outPath + ".part"
	var err error
	switch c.Container {
	case "mp4", "m4a":
		err = writeMP4(tmpOut, tracks)
	case "webm":
		err = writeMKV(tmpOut, tracks, true)
	default:
		err = writeMKV(tmpOut, tracks, false)
	}
	cleanup()
	if err != nil {
		os.Remove(tmpOut)
		return fmt.Errorf("unione stream: %w", err)
	}
	if err := os.Rename(tmpOut, outPath); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "fatto.")
	fmt.Fprintln(os.Stderr, selStyle.Render("✔ "+outPath))
	return nil
}

func showProgress(formats []*Format, counters []*progressCounter, done chan struct{}) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	var total int64
	for _, c := range counters {
		total += c.total
	}
	render := func() {
		var cur int64
		var parts []string
		for i, c := range counters {
			d := c.done.Load()
			cur += d
			name := "Audio"
			if formats[i].IsVideo() {
				name = "Video"
			}
			parts = append(parts, fmt.Sprintf("%s %3d%%", name, int(d*100/max(c.total, 1))))
		}
		el := time.Since(start).Seconds()
		speed := float64(cur) / max(el, 0.001)
		eta := ""
		if speed > 0 && cur < total {
			s := int(float64(total-cur) / speed)
			eta = fmt.Sprintf("  ETA %d:%02d", s/60, s%60)
		}
		barW := 30
		fill := min(int(float64(barW)*float64(cur)/float64(max(total, 1))), barW)
		bar := strings.Repeat("█", fill) + strings.Repeat("░", barW-fill)
		fmt.Fprintf(os.Stderr, "\r%s %s  %s / %s  %.1f MB/s%s   ", bar, strings.Join(parts, "  "),
			humanSize(cur), humanSize(total), speed/1e6, eta)
	}
	for {
		select {
		case <-done:
			render()
			fmt.Fprintln(os.Stderr)
			return
		case <-tick.C:
			render()
		}
	}
}

func sanitize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r < 32, r == '/', r == '\\', r == 0x7f:
			return '_'
		case strings.ContainsRune(`:*?"<>|`, r):
			return '_'
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len([]rune(s)) > 150 {
		s = string([]rune(s)[:150])
	}
	if s == "" {
		s = "video"
	}
	return s
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, errStyle.Render("Errore: ")+err.Error())
	os.Exit(1)
}
