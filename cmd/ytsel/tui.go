package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const audioOnlyLabel = "solo audio"

var (
	// toni intermedi: leggibili sia su sfondo nero sia su sfondo bianco
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("127")) // magenta
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))            // grigio medio
	selStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("29"))  // verde
	valStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("32"))  // blu
	errStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("160")) // rosso
	boxStyle   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1).BorderForeground(lipgloss.Color("62"))
)

type row struct {
	label   string
	opts    []string
	idx     int
	enabled bool
}

func (r *row) value() string {
	if len(r.opts) == 0 {
		return "—"
	}
	return r.opts[r.idx]
}

// setPreferred seleziona il primo valore di pref presente tra le opzioni.
func (r *row) setPreferred(pref ...string) {
	for _, p := range pref {
		for i, o := range r.opts {
			if o == p {
				r.idx = i
				return
			}
		}
	}
	r.idx = 0
}

// Choice è il risultato della selezione.
type Choice struct {
	Video     *Format // nil = solo audio
	Audio     *Format
	Container string
}

type Defaults struct {
	Height    int
	VCodec    string
	ACodec    string
	Lang      string
	Container string
}

type infoMsg struct {
	video *Video
	err   error
}

// indici delle righe della TUI
const (
	rowRes = iota
	rowVCodec
	rowLang
	rowACodec
	rowCont
)

type model struct {
	videoID string
	defs    Defaults
	spin    spinner.Model
	loading bool
	err     error
	info    *Video
	langs   []Lang
	rows    []row
	cursor  int
	choice  *Choice
	vf, af  *Format
}

func newModel(videoID string, defs Defaults) model {
	s := spinner.New()
	s.Spinner = spinner.Dot
	return model{videoID: videoID, defs: defs, spin: s, loading: true}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.spin.Tick, func() tea.Msg {
		v, err := Extract(m.videoID)
		return infoMsg{v, err}
	})
}

func (m *model) setup(v *Video) {
	m.info = v
	hs := v.heights()
	resOpts := make([]string, 0, len(hs)+1)
	for _, h := range hs {
		resOpts = append(resOpts, fmt.Sprintf("%dp", h))
	}
	resOpts = append(resOpts, audioOnlyLabel)

	m.langs = v.languages()
	langRow := row{label: "Lingua audio", opts: []string{"traccia unica"}}
	if len(m.langs) > 0 {
		langRow = row{label: "Lingua audio", enabled: true}
		for _, l := range m.langs {
			langRow.opts = append(langRow.opts, l.Label)
		}
		// default: lingua richiesta se presente, altrimenti l'originale (prima della lista)
		for i := len(m.langs) - 1; i >= 0; i-- { // all'indietro: vince la prima corrispondenza
			if c := m.langs[i].Code; c == m.defs.Lang || langBase(c) == m.defs.Lang {
				langRow.idx = i
			}
		}
	}

	m.rows = []row{
		rowRes:    {label: "Risoluzione", opts: resOpts, enabled: true},
		rowVCodec: {label: "Codec video", enabled: true},
		rowLang:   langRow,
		rowACodec: {label: "Codec audio", enabled: true},
		rowCont:   {label: "Contenitore", enabled: true},
	}
	// default: risoluzione richiesta, o la più alta inferiore, o la minima disponibile
	idx := -1
	for i, h := range hs {
		if h <= m.defs.Height {
			idx = i
			break
		}
	}
	if idx < 0 {
		idx = max(len(hs)-1, 0)
	}
	m.rows[rowRes].idx = idx
	m.refresh(true)
}

func (m *model) audioOnly() bool { return m.rows[rowRes].value() == audioOnlyLabel }

func (m *model) height() int {
	var h int
	fmt.Sscanf(m.rows[rowRes].value(), "%dp", &h)
	return h
}

// lang: codice della lingua scelta ("" = traccia unica/originale).
func (m *model) lang() string {
	if len(m.langs) == 0 {
		return ""
	}
	return m.langs[m.rows[rowLang].idx].Code
}

// refresh ricalcola le opzioni dipendenti, gli stream scelti e i contenitori compatibili.
func (m *model) refresh(initial bool) {
	vr, ar, cr := &m.rows[rowVCodec], &m.rows[rowACodec], &m.rows[rowCont]
	if m.audioOnly() {
		vr.opts, vr.idx, vr.enabled = nil, 0, false
	} else {
		prev := vr.value()
		vr.enabled = true
		vr.opts = m.info.videoCodecs(m.height())
		if initial {
			vr.setPreferred(m.defs.VCodec, "h264", "vp9", "av1")
		} else {
			vr.setPreferred(prev, m.defs.VCodec, "h264", "vp9", "av1")
		}
	}
	prevA := ar.value()
	ar.opts = m.info.audioCodecs(m.lang())
	if initial {
		ar.setPreferred(m.defs.ACodec, "aac", "opus")
	} else {
		ar.setPreferred(prevA, m.defs.ACodec, "aac", "opus")
	}

	m.af = m.info.bestAudio(ar.value(), m.lang())
	m.vf = nil
	if !m.audioOnly() {
		m.vf = m.info.bestVideo(m.height(), vr.value())
	}
	prevC := cr.value()
	cr.opts = containersFor(m.vf, m.af)
	if initial {
		cr.setPreferred(m.defs.Container, "mp4", "m4a", "webm", "mkv")
	} else {
		cr.setPreferred(prevC, m.defs.Container, "mp4", "m4a", "webm", "mkv")
	}
}

func (m *model) buildChoice() *Choice {
	if m.af == nil || (!m.audioOnly() && m.vf == nil) || len(m.rows[rowCont].opts) == 0 {
		return nil
	}
	return &Choice{Video: m.vf, Audio: m.af, Container: m.rows[rowCont].value()}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !m.loading {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case infoMsg:
		m.loading = false
		if msg.err != nil {
			m.err = msg.err
			return m, tea.Quit
		}
		m.setup(msg.video)
		return m, nil
	case tea.KeyMsg:
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 {
			// più tasti arrivati insieme: processali uno alla volta
			var cur tea.Model = m
			var cmd tea.Cmd
			for _, r := range msg.Runes {
				cur, cmd = cur.(model).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
				if cur.(model).choice != nil {
					break
				}
			}
			return cur, cmd
		}
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			return m, tea.Quit
		}
		if m.loading || m.info == nil {
			return m, nil
		}
		switch msg.String() {
		case "up", "k", "shift+tab":
			m.move(-1)
		case "down", "j", "tab":
			m.move(1)
		case "left", "h":
			m.change(-1)
		case "right", "l", " ":
			m.change(1)
		case "enter":
			if c := m.buildChoice(); c != nil {
				m.choice = c
				return m, tea.Quit
			}
		}
	}
	return m, nil
}

func (m *model) move(d int) {
	n := len(m.rows)
	for i := 0; i < n; i++ {
		m.cursor = (m.cursor + d + n) % n
		if m.rows[m.cursor].enabled {
			return
		}
	}
}

func (m *model) change(d int) {
	r := &m.rows[m.cursor]
	if !r.enabled || len(r.opts) == 0 {
		return
	}
	r.idx = (r.idx + d + len(r.opts)) % len(r.opts)
	m.refresh(false)
}

func (m model) View() string {
	if m.loading {
		return fmt.Sprintf("\n %s Recupero informazioni sul video...\n", m.spin.View())
	}
	if m.err != nil || m.info == nil || m.choice != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(m.info.Title) + "\n")
	meta := m.info.Author
	if d := m.info.Duration; d > 0 {
		meta += fmt.Sprintf("  ·  %d:%02d:%02d", d/3600, d/60%60, d%60)
	}
	b.WriteString(dimStyle.Render(meta) + "\n\n")

	for i, r := range m.rows {
		cur := "  "
		lbl := fmt.Sprintf("%-12s", r.label)
		if i == m.cursor {
			cur = selStyle.Render("▸ ")
			lbl = selStyle.Render(lbl)
		}
		var v string
		if !r.enabled || len(r.opts) == 0 {
			v = dimStyle.Render(r.value())
		} else {
			v = dimStyle.Render("‹ ") + valStyle.Render(r.value()) + dimStyle.Render(" ›")
			v += dimStyle.Render(fmt.Sprintf("  (%d/%d)", r.idx+1, len(r.opts)))
		}
		b.WriteString(cur + lbl + " " + v + "\n")
	}

	b.WriteString("\n")
	var total int64
	if !m.audioOnly() {
		if m.vf == nil {
			b.WriteString(errStyle.Render("Video: nessuno stream con questa combinazione") + "\n")
		} else {
			total += m.vf.Size
			b.WriteString(fmt.Sprintf("Video: %s  %s\n", describeVideo(m.vf), humanSize(m.vf.Size)))
		}
	}
	if m.af == nil {
		b.WriteString(errStyle.Render("Audio: nessuno stream con questo codec") + "\n")
	} else {
		total += m.af.Size
		b.WriteString(fmt.Sprintf("Audio: %s  %s\n", describeAudio(m.af), humanSize(m.af.Size)))
	}
	b.WriteString(dimStyle.Render(fmt.Sprintf("Totale: %s", humanSize(total))) + "\n")

	b.WriteString("\n" + dimStyle.Render("↑/↓ campo · ←/→ valore · Invio scarica · q esci"))
	return "\n" + boxStyle.Render(b.String()) + "\n"
}
