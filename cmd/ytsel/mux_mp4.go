package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sort"
)

// writeMP4 unisce le tracce (sorgenti mp4) in un MP4 progressivo con moov in testa.
func writeMP4(ctx context.Context, outPath string, tracks []*Track) error {
	for _, t := range tracks {
		if t.trak == nil {
			return fmt.Errorf("la traccia %s non viene da un mp4", t.Codec)
		}
	}

	// 1) chunk di ~1 secondo per traccia, interlacciati per tempo
	type chunk struct {
		track, first, count int
		start               float64
		size                int64
	}
	var chunks []chunk
	for ti, t := range tracks {
		ts := int64(t.Timescale)
		for i := 0; i < len(t.Samples); {
			c := chunk{track: ti, first: i, start: float64(t.Samples[i].DTS) / float64(ts)}
			startDTS := t.Samples[i].DTS
			for i < len(t.Samples) && (c.count == 0 || t.Samples[i].DTS-startDTS < ts) {
				c.size += int64(t.Samples[i].Size)
				c.count++
				i++
			}
			chunks = append(chunks, c)
		}
	}
	sort.SliceStable(chunks, func(a, b int) bool { return chunks[a].start < chunks[b].start })

	var total int64
	chunkRel := make([][]int64, len(tracks)) // offset relativo all'inizio dei dati
	chunkCount := make([][]int, len(tracks)) // campioni per chunk
	for _, c := range chunks {
		chunkRel[c.track] = append(chunkRel[c.track], total)
		chunkCount[c.track] = append(chunkCount[c.track], c.count)
		total += c.size
	}
	use64 := total > 0xFFFFFFFF-(64<<20)

	ftyp := mp4Ftyp(tracks)
	build := func(base int64) []byte {
		var traks [][]byte
		var movieDur uint64
		for ti, t := range tracks {
			offs := make([]uint64, len(chunkRel[ti]))
			for i, r := range chunkRel[ti] {
				offs[i] = uint64(base + r)
			}
			trak, d := mp4Trak(t, uint32(ti+1), offs, chunkCount[ti], use64)
			traks = append(traks, trak)
			movieDur = max(movieDur, d)
		}
		parts := [][]byte{mp4Mvhd(movieDur, uint32(len(tracks)+1))}
		parts = append(parts, traks...)
		return box("moov", parts...)
	}
	moov := build(0)
	const mdatHdr = 16
	base := int64(len(ftyp)+len(moov)) + mdatHdr
	moov = build(base)

	// 2) scrittura
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	w := bufio.NewWriterSize(out, 4<<20)
	w.Write(ftyp)
	w.Write(moov)
	hdr := make([]byte, mdatHdr)
	binary.BigEndian.PutUint32(hdr[0:], 1)
	copy(hdr[4:], "mdat")
	binary.BigEndian.PutUint64(hdr[8:], uint64(total+mdatHdr))
	w.Write(hdr)

	srcs := make([]*os.File, len(tracks))
	for i, t := range tracks {
		if srcs[i], err = os.Open(t.Path); err != nil {
			return err
		}
		defer srcs[i].Close()
	}
	for _, c := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		t := tracks[c.track]
		// copia per tratti contigui nel file sorgente
		i := c.first
		for i < c.first+c.count {
			start := t.Samples[i].Off
			end := start + int64(t.Samples[i].Size)
			i++
			for i < c.first+c.count && t.Samples[i].Off == end {
				end += int64(t.Samples[i].Size)
				i++
			}
			if _, err := io.Copy(w, io.NewSectionReader(srcs[c.track], start, end-start)); err != nil {
				return err
			}
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return out.Close()
}

// ---- helper per box ----

func box(typ string, parts ...[]byte) []byte {
	n := 8
	for _, p := range parts {
		n += len(p)
	}
	b := make([]byte, 8, n)
	binary.BigEndian.PutUint32(b, uint32(n))
	copy(b[4:], typ)
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func fullBox(typ string, version byte, flags uint32, parts ...[]byte) []byte {
	vf := u32(uint32(version)<<24 | flags&0xFFFFFF)
	return box(typ, append([][]byte{vf}, parts...)...)
}

func u16(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }
func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func u64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }

func cat(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

var unityMatrix = cat(u32(0x00010000), u32(0), u32(0), u32(0), u32(0x00010000), u32(0), u32(0), u32(0), u32(0x40000000))

func mp4Ftyp(tracks []*Track) []byte {
	compat := [][]byte{[]byte("isom"), []byte("iso2")}
	for _, t := range tracks {
		switch t.Codec {
		case "h264":
			compat = append(compat, []byte("avc1"))
		case "av1":
			compat = append(compat, []byte("av01"))
		}
	}
	compat = append(compat, []byte("mp41"))
	return box("ftyp", append([][]byte{[]byte("isom"), u32(512)}, compat...)...)
}

const movieTimescale = 1000

func mp4Mvhd(dur uint64, nextID uint32) []byte {
	tail := cat(u32(0x00010000), u16(0x0100), u16(0), u32(0), u32(0), unityMatrix,
		make([]byte, 24), u32(nextID))
	if dur > 0xFFFFFFFF {
		return fullBox("mvhd", 1, 0, u64(0), u64(0), u32(movieTimescale), u64(dur), tail)
	}
	return fullBox("mvhd", 0, 0, u32(0), u32(0), u32(movieTimescale), u32(uint32(dur)), tail)
}

func mp4Trak(t *Track, id uint32, chunkOffs []uint64, chunkCounts []int, use64 bool) ([]byte, uint64) {
	mediaDur := uint64(t.duration())
	movieDur := mediaDur * movieTimescale / uint64(t.Timescale)

	// tkhd
	var vol uint16
	var width, height uint32
	if t.Video {
		width, height = uint32(t.trak.Tkhd.Width), uint32(t.trak.Tkhd.Height)
		if width == 0 {
			width, height = uint32(t.Width)<<16, uint32(t.Height)<<16
		}
	} else {
		vol = 0x0100
	}
	var tkhd []byte
	tkTail := cat(u32(0), u32(0), u16(0), u16(0), u16(vol), u16(0), unityMatrix, u32(width), u32(height))
	if movieDur > 0xFFFFFFFF {
		tkhd = fullBox("tkhd", 1, 3, u64(0), u64(0), u32(id), u32(0), u64(movieDur), tkTail)
	} else {
		tkhd = fullBox("tkhd", 0, 3, u32(0), u32(0), u32(id), u32(0), u32(uint32(movieDur)), tkTail)
	}

	// edts: conserva lo spostamento iniziale dell'edit list sorgente
	var edts []byte
	if t.startShift > 0 {
		segDur := (mediaDur - min(mediaDur, uint64(t.startShift))) * movieTimescale / uint64(t.Timescale)
		elst := fullBox("elst", 1, 0, u32(1), u64(segDur), u64(uint64(t.startShift)), u16(1), u16(0))
		edts = box("edts", elst)
	}

	// mdhd
	src := t.trak.Mdia.Mdhd
	var mdhd []byte
	if mediaDur > 0xFFFFFFFF {
		mdhd = fullBox("mdhd", 1, 0, u64(0), u64(0), u32(t.Timescale), u64(mediaDur), u16(src.Language), u16(0))
	} else {
		mdhd = fullBox("mdhd", 0, 0, u32(0), u32(0), u32(t.Timescale), u32(uint32(mediaDur)), u16(src.Language), u16(0))
	}

	minf := t.trak.Mdia.Minf
	var mhd, dinf []byte
	if minf.Vmhd != nil {
		mhd = encodeBox(minf.Vmhd)
	} else if minf.Smhd != nil {
		mhd = encodeBox(minf.Smhd)
	} else if t.Video {
		mhd = fullBox("vmhd", 0, 1, make([]byte, 8))
	} else {
		mhd = fullBox("smhd", 0, 0, make([]byte, 4))
	}
	if minf.Dinf != nil {
		dinf = encodeBox(minf.Dinf)
	} else {
		dinf = box("dinf", fullBox("dref", 0, 0, u32(1), fullBox("url ", 0, 1)))
	}

	stbl := box("stbl", stblBoxes(t, chunkOffs, chunkCounts, use64)...)
	parts := [][]byte{tkhd}
	if edts != nil {
		parts = append(parts, edts)
	}
	parts = append(parts, box("mdia", mdhd, encodeBox(t.trak.Mdia.Hdlr), box("minf", mhd, dinf, stbl)))
	return box("trak", parts...), movieDur
}

func stblBoxes(t *Track, chunkOffs []uint64, chunkCounts []int, use64 bool) [][]byte {
	s := t.Samples
	out := [][]byte{encodeBox(t.trak.Mdia.Minf.Stbl.Stsd)}

	// stts
	var stts []byte
	n := 0
	for i := 0; i < len(s); {
		j := i
		for j < len(s) && s[j].Dur == s[i].Dur {
			j++
		}
		stts = append(stts, cat(u32(uint32(j-i)), u32(s[i].Dur))...)
		n++
		i = j
	}
	out = append(out, fullBox("stts", 0, 0, u32(uint32(n)), stts))

	// ctts
	hasCTS, neg := false, false
	for _, x := range s {
		if x.CTS != 0 {
			hasCTS = true
		}
		if x.CTS < 0 {
			neg = true
		}
	}
	if hasCTS {
		var ctts []byte
		n = 0
		for i := 0; i < len(s); {
			j := i
			for j < len(s) && s[j].CTS == s[i].CTS {
				j++
			}
			ctts = append(ctts, cat(u32(uint32(j-i)), u32(uint32(s[i].CTS)))...)
			n++
			i = j
		}
		var ver byte
		if neg {
			ver = 1
		}
		out = append(out, fullBox("ctts", ver, 0, u32(uint32(n)), ctts))
	}

	// stss (solo se non sono tutti keyframe)
	var keys []byte
	nk := 0
	for i, x := range s {
		if x.Key {
			keys = append(keys, u32(uint32(i+1))...)
			nk++
		}
	}
	if nk < len(s) {
		out = append(out, fullBox("stss", 0, 0, u32(uint32(nk)), keys))
	}

	// stsc
	var stsc []byte
	n = 0
	for i := 0; i < len(chunkCounts); i++ {
		if i == 0 || chunkCounts[i] != chunkCounts[i-1] {
			stsc = append(stsc, cat(u32(uint32(i+1)), u32(uint32(chunkCounts[i])), u32(1))...)
			n++
		}
	}
	out = append(out, fullBox("stsc", 0, 0, u32(uint32(n)), stsc))

	// stsz
	uniform := true
	for _, x := range s {
		if x.Size != s[0].Size {
			uniform = false
			break
		}
	}
	if uniform {
		out = append(out, fullBox("stsz", 0, 0, u32(s[0].Size), u32(uint32(len(s)))))
	} else {
		sz := make([]byte, 0, 4*len(s))
		for _, x := range s {
			sz = append(sz, u32(x.Size)...)
		}
		out = append(out, fullBox("stsz", 0, 0, u32(0), u32(uint32(len(s))), sz))
	}

	// stco / co64
	if use64 {
		b := make([]byte, 0, 8*len(chunkOffs))
		for _, o := range chunkOffs {
			b = append(b, u64(o)...)
		}
		out = append(out, fullBox("co64", 0, 0, u32(uint32(len(chunkOffs))), b))
	} else {
		b := make([]byte, 0, 4*len(chunkOffs))
		for _, o := range chunkOffs {
			b = append(b, u32(uint32(o))...)
		}
		out = append(out, fullBox("stco", 0, 0, u32(uint32(len(chunkOffs))), b))
	}
	return out
}
