package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/Eyevinn/mp4ff/mp4"
)

// Sample è un frame/pacchetto nel file sorgente (tempi nella timescale della traccia).
type Sample struct {
	Off  int64
	Size uint32
	DTS  int64
	CTS  int32 // offset di composizione (PTS = DTS + CTS)
	Dur  uint32
	Key  bool
}

// Track è una traccia letta da un file scaricato (mp4 frammentato DASH o webm).
type Track struct {
	Path      string
	Video     bool
	Codec     string // h264, av1, vp9, aac, opus
	Timescale uint32
	Samples   []Sample

	// metadati per Matroska
	Width, Height int
	SampleRate    float64
	Channels      int
	CodecPrivate  []byte
	mkvCodecID    string
	mkvRaw        []ebmlElem // figli della TrackEntry originale (sorgenti webm)
	startShift    int64      // da sottrarre ai PTS (edit list mp4)

	// solo sorgenti mp4
	trak *mp4.TrakBox
}

func (t *Track) duration() int64 {
	if len(t.Samples) == 0 {
		return 0
	}
	last := t.Samples[len(t.Samples)-1]
	return last.DTS + int64(last.Dur) - t.Samples[0].DTS
}

func openTrack(path, ext, codec string, video bool) (*Track, error) {
	var t *Track
	var err error
	if ext == "mp4" {
		t, err = readMP4Track(path)
	} else {
		t, err = readWebMTrack(path)
	}
	if err != nil {
		return nil, fmt.Errorf("lettura %s: %w", path, err)
	}
	t.Path, t.Codec, t.Video = path, codec, video
	if len(t.Samples) == 0 {
		return nil, fmt.Errorf("lettura %s: nessun campione", path)
	}
	return t, nil
}

// ---------- MP4 frammentato (DASH) ----------

func readMP4Track(path string) (*Track, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	f, err := mp4.DecodeFile(fh, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return nil, err
	}
	if f.Init == nil || f.Init.Moov == nil || f.Init.Moov.Trak == nil {
		return nil, fmt.Errorf("mp4 senza init segment")
	}
	moov := f.Init.Moov
	trak := moov.Trak
	t := &Track{trak: trak, Timescale: trak.Mdia.Mdhd.Timescale}
	var trex *mp4.TrexBox
	if moov.Mvex != nil {
		for _, tr := range moov.Mvex.Trexs {
			if tr.TrackID == trak.Tkhd.TrackID {
				trex = tr
			}
		}
	}
	if trex == nil {
		trex = &mp4.TrexBox{TrackID: trak.Tkhd.TrackID}
	}
	nextDTS := int64(0)
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			moof := frag.Moof
			for _, traf := range moof.Trafs {
				tfhd := traf.Tfhd
				if tfhd.TrackID != trak.Tkhd.TrackID {
					continue
				}
				if traf.Tfdt != nil {
					nextDTS = int64(traf.Tfdt.BaseMediaDecodeTime())
				}
				base := int64(moof.StartPos)
				if tfhd.Flags&0x01 != 0 {
					base = int64(tfhd.BaseDataOffset)
				}
				off := base
				for _, trun := range traf.Truns {
					trun.AddSampleDefaultValues(tfhd, trex)
					if trun.Flags&0x01 != 0 {
						off = base + int64(trun.DataOffset)
					}
					for i, s := range trun.Samples {
						flags := s.Flags
						if i == 0 {
							if ff, ok := trun.FirstSampleFlags(); ok {
								flags = ff
							}
						}
						t.Samples = append(t.Samples, Sample{
							Off: off, Size: s.Size, DTS: nextDTS, CTS: s.CompositionTimeOffset,
							Dur: s.Dur, Key: flags&0x10000 == 0, // sample_is_non_sync_sample
						})
						off += int64(s.Size)
						nextDTS += int64(s.Dur)
					}
				}
			}
		}
	}

	// edit list del sorgente: sposta l'inizio della presentazione
	if trak.Edts != nil && len(trak.Edts.Elst) > 0 {
		for _, e := range trak.Edts.Elst[0].Entries {
			if e.MediaTime > 0 {
				t.startShift = e.MediaTime
				break
			}
		}
	}

	// metadati codec per Matroska
	stsd := trak.Mdia.Minf.Stbl.Stsd
	if stsd == nil || len(stsd.Children) == 0 {
		return nil, fmt.Errorf("stsd mancante")
	}
	switch se := stsd.Children[0].(type) {
	case *mp4.VisualSampleEntryBox:
		t.Width, t.Height = int(se.Width), int(se.Height)
		switch {
		case se.AvcC != nil:
			t.mkvCodecID, t.CodecPrivate = "V_MPEG4/ISO/AVC", boxPayload(se.AvcC)
		case se.Av1C != nil:
			t.mkvCodecID, t.CodecPrivate = "V_AV1", boxPayload(se.Av1C)
		case se.VppC != nil:
			t.mkvCodecID = "V_VP9"
		default:
			return nil, fmt.Errorf("codec video %s non supportato", se.Type())
		}
	case *mp4.AudioSampleEntryBox:
		t.SampleRate, t.Channels = float64(se.SampleRate), int(se.ChannelCount)
		if se.Esds == nil || se.Esds.DecConfigDescriptor == nil || se.Esds.DecConfigDescriptor.DecSpecificInfo == nil {
			return nil, fmt.Errorf("configurazione AAC mancante")
		}
		t.mkvCodecID = "A_AAC"
		t.CodecPrivate = se.Esds.DecConfigDescriptor.DecSpecificInfo.DecConfig
		if sr, ch := parseASC(t.CodecPrivate); sr > 0 {
			t.SampleRate = float64(sr)
			if ch > 0 {
				t.Channels = ch
			}
		}
	default:
		return nil, fmt.Errorf("sample entry %s non supportata", stsd.Children[0].Type())
	}
	return t, nil
}

func boxPayload(b mp4.Box) []byte {
	var buf bytes.Buffer
	if err := b.Encode(&buf); err != nil {
		return nil
	}
	return buf.Bytes()[8:]
}

func encodeBox(b mp4.Box) []byte {
	var buf bytes.Buffer
	_ = b.Encode(&buf)
	return buf.Bytes()
}

// parseASC legge sample rate e canali da un AudioSpecificConfig AAC.
func parseASC(b []byte) (int, int) {
	if len(b) < 2 {
		return 0, 0
	}
	rates := []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
	v := uint32(b[0])<<24 | uint32(b[1])<<16
	if len(b) > 2 {
		v |= uint32(b[2]) << 8
	}
	if len(b) > 3 {
		v |= uint32(b[3])
	}
	// 5 bit object type, 4 bit freq index, 4 bit channel config
	if v>>27 == 31 {
		return 0, 0 // object type esteso: non gestito
	}
	fi := (v >> 23) & 0xF
	if fi == 15 {
		return 0, 0
	}
	if int(fi) >= len(rates) {
		return 0, 0
	}
	cc := int((v >> 19) & 0xF)
	ch := cc
	switch cc {
	case 7:
		ch = 8
	case 0:
		ch = 0
	}
	return rates[fi], ch
}

// ---------- WebM / Matroska ----------

const (
	idEBML           = 0x1A45DFA3
	idSegment        = 0x18538067
	idSeekHead       = 0x114D9B74
	idSeek           = 0x4DBB
	idSeekID         = 0x53AB
	idSeekPosition   = 0x53AC
	idInfo           = 0x1549A966
	idTimestampScale = 0x2AD7B1
	idDuration       = 0x4489
	idMuxingApp      = 0x4D80
	idWritingApp     = 0x5741
	idTracks         = 0x1654AE6B
	idTrackEntry     = 0xAE
	idTrackNumber    = 0xD7
	idTrackUID       = 0x73C5
	idTrackType      = 0x83
	idFlagLacing     = 0x9C
	idCodecID        = 0x86
	idCodecPrivate   = 0x63A2
	idLanguage       = 0x22B59C
	idDefaultDur     = 0x23E383
	idVideo          = 0xE0
	idPixelWidth     = 0xB0
	idPixelHeight    = 0xBA
	idAudio          = 0xE1
	idSamplingFreq   = 0xB5
	idChannels       = 0x9F
	idCluster        = 0x1F43B675
	idTimestamp      = 0xE7
	idSimpleBlock    = 0xA3
	idBlockGroup     = 0xA0
	idBlock          = 0xA1
	idReferenceBlock = 0xFB
	idCues           = 0x1C53BB6B
	idCuePoint       = 0xBB
	idCueTime        = 0xB3
	idCueTrackPos    = 0xB7
	idCueTrack       = 0xF7
	idCueClusterPos  = 0xF1
	idVoid           = 0xEC
	idTags           = 0x1254C367
	idChapters       = 0x1043A770
	idAttachments    = 0x1941A469
)

type ebmlElem struct {
	ID   uint32
	Data []byte
}

const unknownSize = -1

// readElemHeader legge ID e dimensione di un elemento EBML a partire da pos.
func readElemHeader(r io.ReaderAt, pos int64) (id uint32, size int64, hdrLen int, err error) {
	var b [12]byte
	n, err := r.ReadAt(b[:], pos)
	if n < 2 {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return 0, 0, 0, err
	}
	// ID: vint con marcatore incluso
	l := vintLen(b[0])
	if l == 0 || l > 4 || l > n {
		return 0, 0, 0, fmt.Errorf("ID EBML non valido a %d", pos)
	}
	for i := 0; i < l; i++ {
		id = id<<8 | uint32(b[i])
	}
	sl := vintLen(b[l])
	if sl == 0 || l+sl > n {
		return 0, 0, 0, fmt.Errorf("dimensione EBML non valida a %d", pos)
	}
	v := uint64(b[l]) & (0xFF >> sl)
	allOnes := v == uint64(0xFF>>sl)
	for i := 1; i < sl; i++ {
		v = v<<8 | uint64(b[l+i])
		if b[l+i] != 0xFF {
			allOnes = false
		}
	}
	size = int64(v)
	if allOnes {
		size = unknownSize
	}
	return id, size, l + sl, nil
}

func vintLen(b byte) int {
	for i := 0; i < 8; i++ {
		if b&(0x80>>i) != 0 {
			return i + 1
		}
	}
	return 0
}

func readUint(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

func readWebMTrack(path string) (*Track, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := st.Size()

	t := &Track{}
	tsScale := uint64(1000000)
	var defaultDur uint64
	readAll := func(pos, size int64) ([]byte, error) {
		b := make([]byte, size)
		_, err := fh.ReadAt(b, pos)
		return b, err
	}

	pos := int64(0)
	var segStart, segEnd int64 = -1, fileSize
	for pos < fileSize {
		id, size, hl, err := readElemHeader(fh, pos)
		if err != nil {
			return nil, err
		}
		if id == idSegment {
			segStart = pos + int64(hl)
			if size != unknownSize {
				segEnd = segStart + size
			}
			break
		}
		if size == unknownSize {
			return nil, fmt.Errorf("elemento di dimensione ignota fuori dal segmento")
		}
		pos += int64(hl) + size
	}
	if segStart < 0 {
		return nil, fmt.Errorf("segmento Matroska non trovato")
	}

	var block [16]byte
	addBlock := func(dataPos, dataSize int64, clusterTS int64, keyHint int) error {
		n, _ := fh.ReadAt(block[:], dataPos)
		if n < 4 {
			return fmt.Errorf("blocco troncato")
		}
		tl := vintLen(block[0])
		if tl == 0 || tl+3 > n {
			return fmt.Errorf("blocco non valido")
		}
		rel := int16(binary.BigEndian.Uint16(block[tl : tl+2]))
		flags := block[tl+2]
		if flags&0x06 != 0 {
			return fmt.Errorf("lacing non supportato")
		}
		key := flags&0x80 != 0
		if keyHint >= 0 {
			key = keyHint == 1
		}
		hdr := int64(tl + 3)
		t.Samples = append(t.Samples, Sample{
			Off: dataPos + hdr, Size: uint32(dataSize - hdr),
			DTS: clusterTS + int64(rel), Key: key,
		})
		return nil
	}

	pos = segStart
	for pos < segEnd {
		id, size, hl, err := readElemHeader(fh, pos)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return nil, err
		}
		body := pos + int64(hl)
		switch id {
		case idInfo:
			b, err := readAll(body, size)
			if err != nil {
				return nil, err
			}
			for _, e := range parseChildren(b) {
				if e.ID == idTimestampScale {
					tsScale = readUint(e.Data)
				}
			}
		case idTracks:
			b, err := readAll(body, size)
			if err != nil {
				return nil, err
			}
			entries := parseChildren(b)
			if len(entries) == 0 || entries[0].ID != idTrackEntry {
				return nil, fmt.Errorf("nessuna traccia")
			}
			t.mkvRaw = parseChildren(entries[0].Data)
			for _, e := range t.mkvRaw {
				switch e.ID {
				case idCodecID:
					t.mkvCodecID = string(e.Data)
				case idCodecPrivate:
					t.CodecPrivate = e.Data
				case idDefaultDur:
					defaultDur = readUint(e.Data)
				case idVideo:
					for _, v := range parseChildren(e.Data) {
						switch v.ID {
						case idPixelWidth:
							t.Width = int(readUint(v.Data))
						case idPixelHeight:
							t.Height = int(readUint(v.Data))
						}
					}
				}
			}
		case idCluster:
			end := body + size
			if size == unknownSize {
				end = segEnd
			}
			var clusterTS int64
			p := body
			for p < end {
				cid, csize, chl, err := readElemHeader(fh, p)
				if err != nil {
					break
				}
				if size == unknownSize && (cid == idCluster || cid == idCues || cid == idTags) {
					break
				}
				cbody := p + int64(chl)
				switch cid {
				case idTimestamp:
					b, err := readAll(cbody, csize)
					if err != nil {
						return nil, err
					}
					clusterTS = int64(readUint(b))
				case idSimpleBlock:
					if err := addBlock(cbody, csize, clusterTS, -1); err != nil {
						return nil, err
					}
				case idBlockGroup:
					b, err := readAll(cbody, csize)
					if err != nil {
						return nil, err
					}
					key := 1
					var blkOff, blkSize int64 = -1, 0
					q := int64(0)
					for q < int64(len(b)) {
						gid, gsize, ghl, err := readElemHeader(bytes.NewReader(b), q)
						if err != nil {
							break
						}
						if gid == idBlock {
							blkOff, blkSize = cbody+q+int64(ghl), gsize
						}
						if gid == idReferenceBlock {
							key = 0
						}
						q += int64(ghl) + gsize
					}
					if blkOff >= 0 {
						if err := addBlock(blkOff, blkSize, clusterTS, key); err != nil {
							return nil, err
						}
					}
				}
				if csize == unknownSize {
					return nil, fmt.Errorf("elemento di dimensione ignota nel cluster")
				}
				p = cbody + csize
			}
			pos = p
			continue
		}
		if size == unknownSize {
			return nil, fmt.Errorf("elemento %x di dimensione ignota", id)
		}
		pos = body + size
	}

	// timescale della traccia: 1e9/TimestampScale tick al secondo
	t.Timescale = uint32(1000000000 / tsScale)
	for i := range t.Samples {
		if i+1 < len(t.Samples) {
			d := t.Samples[i+1].DTS - t.Samples[i].DTS
			if d < 0 {
				d = 0
			}
			t.Samples[i].Dur = uint32(d)
		} else if defaultDur > 0 {
			t.Samples[i].Dur = uint32(defaultDur / tsScale)
		} else if i > 0 {
			t.Samples[i].Dur = t.Samples[i-1].Dur
		}
	}
	for _, e := range t.mkvRaw {
		if e.ID == idAudio {
			for _, a := range parseChildren(e.Data) {
				switch a.ID {
				case idSamplingFreq:
					t.SampleRate = readFloat(a.Data)
				case idChannels:
					t.Channels = int(readUint(a.Data))
				}
			}
		}
	}
	return t, nil
}

func parseChildren(b []byte) []ebmlElem {
	var out []ebmlElem
	r := bytes.NewReader(b)
	pos := int64(0)
	for pos < int64(len(b)) {
		id, size, hl, err := readElemHeader(r, pos)
		if err != nil || size == unknownSize || pos+int64(hl)+size > int64(len(b)) {
			break
		}
		start := pos + int64(hl)
		out = append(out, ebmlElem{ID: id, Data: b[start : start+size]})
		pos = start + size
	}
	return out
}

func readFloat(b []byte) float64 {
	switch len(b) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b))
	}
	return 0
}
