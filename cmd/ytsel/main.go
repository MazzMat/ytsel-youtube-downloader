package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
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
  ytsel -gui [opzioni]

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
  ytsel -gui                                    interfaccia web nel browser
  ytsel -gui -no-browser    (sul server)  +  ssh -L 8765:localhost:8765 server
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
	gui := flag.Bool("gui", false, "avvia l'interfaccia web nel browser")
	listen := flag.String("listen", defaultListen, "indirizzo dell'interfaccia web (con -gui)")
	noBrowser := flag.Bool("no-browser", false, "con -gui: non aprire il browser (es. su un server via ssh -L)")
	showVer := flag.Bool("version", false, "mostra la versione")
	flag.Usage = usage
	flag.Parse()

	if *showVer {
		fmt.Println("ytsel", version)
		return
	}
	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))

	if *gui {
		defs := Defaults{Height: *height, VCodec: *vcodec, ACodec: *acodec, Lang: strings.ToLower(*lang), Container: *container}
		if err := runGUI(*listen, *outDir, defs, !*noBrowser); err != nil {
			fatal(err)
		}
		return
	}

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

	if err := runCLI(video, choice, *outDir); err != nil {
		fatal(err)
	}
}

// runCLI esegue un download nel terminale; Ctrl+C lo annulla e rimuove i file temporanei.
func runCLI(v *Video, c *Choice, outDir string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer v.Close()
	job := newJob(ctx, 1, v, c, outDir)

	done := make(chan error, 1)
	go func() { done <- job.Run() }()

	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var solvingSince time.Time
	lastState := ""
	for {
		select {
		case err := <-done:
			snap := job.Snapshot()
			if lastState == StateDownload {
				printProgress(snap)
				fmt.Fprintln(os.Stderr)
			}
			switch lastState {
			case StateSolving:
				fmt.Fprintln(os.Stderr)
			case StateMuxing:
				if err == nil {
					fmt.Fprintln(os.Stderr, "fatto")
				} else {
					fmt.Fprintln(os.Stderr)
				}
			}
			switch {
			case errors.Is(err, context.Canceled):
				fmt.Fprintln(os.Stderr, errStyle.Render("Annullato.")+" File temporanei rimossi.")
				os.Exit(130)
			case err != nil:
				return err
			case snap.State == StateExists:
				fmt.Fprintf(os.Stderr, "Il file esiste già: %s\n", job.OutPath)
			default:
				fmt.Fprintln(os.Stderr, selStyle.Render("✔ "+job.OutPath))
			}
			return nil
		case <-tick.C:
			snap := job.Snapshot()
			if snap.State != lastState {
				switch {
				case lastState == StateSolving:
					fmt.Fprintf(os.Stderr, dimStyle.Render(" %.0fs")+"\n", time.Since(solvingSince).Seconds())
				case lastState == StateDownload:
					printProgress(snap)
					fmt.Fprintln(os.Stderr)
				}
				switch snap.State {
				case StateSolving:
					solvingSince = time.Now()
					fmt.Fprint(os.Stderr, dimStyle.Render("Risolvo la challenge JS di YouTube..."))
				case StateMuxing:
					fmt.Fprint(os.Stderr, "Unisco audio e video... ")
				}
				lastState = snap.State
			}
			if snap.State == StateDownload {
				printProgress(snap)
			}
		}
	}
}

func printProgress(s JobSnapshot) {
	var parts []string
	for _, p := range s.Parts {
		parts = append(parts, fmt.Sprintf("%s %3d%%", p.Name, p.Pct))
	}
	eta := ""
	if s.ETA >= 0 {
		eta = fmt.Sprintf("  ETA %d:%02d", s.ETA/60, s.ETA%60)
	}
	barW := 30
	fill := min(int(float64(barW)*float64(s.Done)/float64(max(s.Total, 1))), barW)
	bar := strings.Repeat("█", fill) + strings.Repeat("░", barW-fill)
	fmt.Fprintf(os.Stderr, "\r%s %s  %s / %s  %.1f MB/s%s   ", bar, strings.Join(parts, "  "),
		humanSize(s.Done), humanSize(s.Total), s.Speed/1e6, eta)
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
	if len([]rune(s)) > 150 {
		s = string([]rune(s)[:150])
	}
	// Windows non accetta nomi che finiscono con punto o spazio
	s = strings.TrimRight(strings.TrimSpace(s), ". ")
	if s == "" {
		s = "video"
	}
	// né i nomi riservati dei dispositivi (CON, NUL, COM1...)
	switch strings.ToUpper(s) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		s = "_" + s
	}
	return s
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, errStyle.Render("Errore: ")+err.Error())
	os.Exit(1)
}
