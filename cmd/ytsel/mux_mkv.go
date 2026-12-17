package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
)

// ---- encoding EBML ----

func ebmlIDBytes(id uint32) []byte {
	switch {
	case id >= 1<<24:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<16:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<8:
		return []byte{byte(id >> 8), byte(id)}
	}
	return []byte{byte(id)}
}

func ebmlSize(n uint64) []byte {
	for l := 1; l <= 8; l++ {
		if n < (uint64(1)<<(7*l))-1 {
			b := make([]byte, l)
			for i := l - 1; i >= 0; i-- {
				b[i] = byte(n)
				n >>= 8
			}
			b[0] |= 0x80 >> (l - 1)
			return b
		}
	}
	panic("dimensione EBML troppo grande")
}

func ebmlSize8(n uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, n)
	b[0] = 0x01
	return b
}

func el(id uint32, parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	b := append(ebmlIDBytes(id), ebmlSize(uint64(n))...)
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func elUint(id uint32, v uint64) []byte { return el(id, elUintBytes(v)) }

func elFloat(id uint32, f float64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, math.Float64bits(f))
	return el(id, b)
}

func elStr(id uint32, s string) []byte { return el(id, []byte(s)) }

// ---- muxer ----

// writeMKV unisce le tracce in un file Matroska (o WebM se webm=true).
func writeMKV(ctx context.Context, outPath string, tracks []*Track, webm bool) error {
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	w := bufio.NewWriterSize(out, 4<<20)
	var pos int64
	write := func(b []byte) {
		w.Write(b)
		pos += int64(len(b))
	}

	docType := "matroska"
	if webm {
		docType = "webm"
	}
	write(el(idEBML,
		elUint(0x4286, 1), elUint(0x42F7, 1), elUint(0x42F2, 4), elUint(0x42F3, 8),
		elStr(0x4282, docType), elUint(0x4287, 4), elUint(0x4285, 2)))

	segHdrPos := pos
	write(ebmlIDBytes(idSegment))
	write(ebmlSize8(0)) // aggiornata alla fine
	segData := pos

	// spazio riservato per il SeekHead (scritto alla fine)
	const reserve = 128
	seekPos := pos
	write(el(idVoid, make([]byte, reserve-2)))

	// durata in ms
	ptsMS := func(t *Track, s Sample) int64 {
		v := s.DTS + int64(s.CTS) - t.startShift
		return int64(math.Round(float64(v) * 1000 / float64(t.Timescale)))
	}
	var durMS float64
	for _, t := range tracks {
		durMS = math.Max(durMS, float64(t.duration())*1000/float64(t.Timescale))
	}

	infoPos := pos - segData
	write(el(idInfo, elUint(idTimestampScale, 1000000), elStr(idMuxingApp, "ytsel"),
		elStr(idWritingApp, "ytsel "+version), elFloat(idDuration, durMS)))

	tracksPos := pos - segData
	var entries [][]byte
	videoTrack := 0
	for i, t := range tracks {
		num := uint64(i + 1)
		parts := [][]byte{elUint(idTrackNumber, num), elUint(idTrackUID, num*0x9E3779B1)}
		if t.mkvRaw != nil {
			for _, e := range t.mkvRaw {
				if e.ID == idTrackNumber || e.ID == idTrackUID {
					continue
				}
				parts = append(parts, el(e.ID, e.Data))
			}
		} else {
			typ := uint64(2)
			if t.Video {
				typ = 1
			}
			parts = append(parts, elUint(idTrackType, typ), elUint(idFlagLacing, 0),
				elStr(idLanguage, "und"), elStr(idCodecID, t.mkvCodecID))
			if len(t.CodecPrivate) > 0 {
				parts = append(parts, el(idCodecPrivate, t.CodecPrivate))
			}
			if t.Video {
				parts = append(parts, el(idVideo, elUint(idPixelWidth, uint64(t.Width)), elUint(idPixelHeight, uint64(t.Height))))
			} else {
				parts = append(parts, el(idAudio, elFloat(idSamplingFreq, t.SampleRate), elUint(idChannels, uint64(max(t.Channels, 1)))))
			}
		}
		if t.Video && videoTrack == 0 {
			videoTrack = i + 1
		}
		entries = append(entries, el(idTrackEntry, parts...))
	}
	write(el(idTracks, entries...))

	srcs := make([]*os.File, len(tracks))
	for i, t := range tracks {
		if srcs[i], err = os.Open(t.Path); err != nil {
			return err
		}
		defer srcs[i].Close()
	}

	// cluster
	type cue struct{ time, clusterPos int64 }
	var cues []cue
	var cluster []byte
	var clusterTS int64
	clusterOpen := false
	flush := func() {
		if !clusterOpen {
			return
		}
		write(ebmlIDBytes(idCluster))
		write(ebmlSize(uint64(len(cluster))))
		write(cluster)
		cluster = cluster[:0]
		clusterOpen = false
	}

	next := make([]int, len(tracks))
	var frame []byte
	for {
		// prossimo campione in ordine di decodifica (DTS in secondi)
		best := -1
		for i, t := range tracks {
			if next[i] >= len(t.Samples) {
				continue
			}
			if best < 0 {
				best = i
				continue
			}
			a := t.Samples[next[i]].DTS * int64(tracks[best].Timescale)
			b := tracks[best].Samples[next[best]].DTS * int64(t.Timescale)
			if a < b {
				best = i
			}
		}
		if best < 0 {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		t := tracks[best]
		s := t.Samples[next[best]]
		next[best]++
		pts := ptsMS(t, s)

		isVideoKey := t.Video && s.Key && best+1 == videoTrack
		if clusterOpen {
			d := pts - clusterTS
			if (videoTrack > 0 && isVideoKey && d >= 1000) || (videoTrack == 0 && d >= 5000) || d > 30000 || d < -30000 {
				flush()
			}
		}
		if !clusterOpen {
			clusterTS = max(pts, 0)
			if videoTrack == 0 || isVideoKey {
				cues = append(cues, cue{clusterTS, pos - segData})
			}
			cluster = append(cluster, el(idTimestamp, elUintBytes(uint64(clusterTS)))...)
			clusterOpen = true
		}

		if cap(frame) < int(s.Size) {
			frame = make([]byte, s.Size)
		}
		frame = frame[:s.Size]
		if _, err := srcs[best].ReadAt(frame, s.Off); err != nil {
			return fmt.Errorf("lettura campione: %w", err)
		}
		flags := byte(0)
		if s.Key || !t.Video {
			flags = 0x80
		}
		rel := pts - clusterTS
		hdr := []byte{0x80 | byte(best+1), byte(uint16(int16(rel)) >> 8), byte(uint16(int16(rel))), flags}
		cluster = append(cluster, ebmlIDBytes(idSimpleBlock)...)
		cluster = append(cluster, ebmlSize(uint64(len(hdr)+len(frame)))...)
		cluster = append(cluster, hdr...)
		cluster = append(cluster, frame...)
	}
	flush()

	// cues
	cuesPos := pos - segData
	var cps [][]byte
	cueTrack := uint64(max(videoTrack, 1))
	for _, c := range cues {
		cps = append(cps, el(idCuePoint, elUint(idCueTime, uint64(c.time)),
			el(idCueTrackPos, elUint(idCueTrack, cueTrack), elUint(idCueClusterPos, uint64(c.clusterPos)))))
	}
	write(el(idCues, cps...))
	if err := w.Flush(); err != nil {
		return err
	}

	// seek head nello spazio riservato + dimensione del segmento
	seek := func(id uint32, p int64) []byte {
		return el(idSeek, el(idSeekID, ebmlIDBytes(id)), elUint(idSeekPosition, uint64(p)))
	}
	sh := el(idSeekHead, seek(idInfo, infoPos), seek(idTracks, tracksPos), seek(idCues, cuesPos))
	rem := reserve - len(sh)
	if rem < 2 {
		return fmt.Errorf("seekhead troppo grande")
	}
	sh = append(sh, el(idVoid, make([]byte, rem-2))...)
	if _, err := out.WriteAt(sh, seekPos); err != nil {
		return err
	}
	if _, err := out.WriteAt(ebmlSize8(uint64(pos-segData)), segHdrPos+4); err != nil {
		return err
	}
	return out.Close()
}

func elUintBytes(v uint64) []byte {
	var b []byte
	for v > 0 {
		b = append([]byte{byte(v)}, b...)
		v >>= 8
	}
	if len(b) == 0 {
		b = []byte{0}
	}
	return b
}
