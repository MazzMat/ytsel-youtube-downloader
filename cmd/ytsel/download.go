package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const chunkSize = 10 << 20 // come yt-dlp: richieste da 10 MB evitano il throttling

type progressCounter struct {
	done  atomic.Int64
	total int64
}

var dlClient = &http.Client{Timeout: 0}

// downloadFormat scarica uno stream in path, a blocchi con "&range=" e riprovando in caso di errore.
// Si interrompe appena ctx viene annullato.
func downloadFormat(ctx context.Context, f *Format, path string, pc *progressCounter) error {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()

	sep := "&"
	if !strings.Contains(f.URL, "?") {
		sep = "?"
	}
	for start := int64(0); start < f.Size; {
		end := min(start+chunkSize, f.Size) - 1
		var n int64
		var lastErr error
		for attempt := 0; attempt < 6; attempt++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if attempt > 0 {
				select {
				case <-time.After(time.Duration(attempt) * time.Second):
				case <-ctx.Done():
					return ctx.Err()
				}
				if _, err := out.Seek(start, io.SeekStart); err != nil {
					return err
				}
				pc.done.Add(-n)
			}
			n, lastErr = fetchRange(ctx, f.URL+sep+fmt.Sprintf("range=%d-%d", start, end), out, pc)
			if lastErr == nil && n == end-start+1 {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("blocco incompleto (%d/%d byte)", n, end-start+1)
			}
			if strings.Contains(lastErr.Error(), "HTTP 403") && attempt >= 1 {
				return fmt.Errorf("YouTube ha rifiutato il download (403): %w", lastErr)
			}
		}
		if lastErr != nil && n != end-start+1 {
			return lastErr
		}
		start = end + 1
	}
	return nil
}

func fetchRange(ctx context.Context, u string, w io.Writer, pc *progressCounter) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", tvUA)
	req.Header.Set("Origin", "https://www.youtube.com")
	req.Header.Set("Referer", "https://www.youtube.com/")
	resp, err := dlClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	buf := make([]byte, 256<<10)
	var n int64
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			if _, werr := w.Write(buf[:k]); werr != nil {
				return n, werr
			}
			n += int64(k)
			pc.done.Add(int64(k))
		}
		if rerr == io.EOF {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
}
