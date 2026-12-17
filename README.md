# ytsel — YouTube downloader

**[English](#english) · [Italiano](#italiano)**

---

## English

A single static executable (~17 MB, Go, zero dependencies) to download YouTube videos,
picking resolution, codecs, audio language and container with the keyboard.

Defaults: **1080p · H.264 · AAC · MP4 · Italian audio** (when the video has dubbed tracks,
otherwise the original track).

It doesn't install or download anything except the video itself: no yt-dlp, no ffmpeg,
no JavaScript runtime. Made for headless servers you don't want to clutter.

### Features

- Interactive TUI: resolution, video codec (h264 / vp9 / av1), audio language,
  audio codec (aac / opus), container; shows the exact streams and sizes
- Non-interactive mode (`-y`) for scripts
- Audio-only downloads (m4a / webm / mka)
- Parallel, chunked downloads (fast, no throttling)
- Audio/video merging written in pure Go, no ffmpeg needed

### Install

Build it with Go:

```sh
go install github.com/MazzMat/ytsel-youtube-downloader/cmd/ytsel@latest
```

or cross-compile all targets with Docker (no local Go needed):

```sh
./build.sh          # -> dist/ytsel-{linux,darwin}-{amd64,arm64}
```

### Usage

```sh
ytsel https://youtu.be/XXXX                    # TUI
ytsel -o ~/videos https://youtu.be/XXXX        # output directory
ytsel -y https://youtu.be/XXXX                 # no TUI, use defaults
ytsel -res 2160 -vcodec vp9 -format mkv https://youtu.be/XXXX
ytsel -lang en https://youtu.be/XXXX           # English audio if available
ytsel -list https://youtu.be/XXXX              # list all streams
```

Keys: `↑/↓` field · `←/→` value · `Enter` download · `q` quit.

### How it works

- **Extraction**: calls YouTube's InnerTube API as the "TV Samsung" client, the same one
  yt-dlp uses by default (no PO token needed).
- **JS challenge**: YouTube obfuscates stream URLs (the `n` parameter). The binary embeds
  yt-dlp's official solver ([yt-dlp/ejs](https://github.com/yt-dlp/ejs)) and runs it with
  [goja](https://github.com/dop251/goja), a pure-Go JavaScript engine. Solving takes
  10–25 s, but it starts in the background while you pick the format.
- **Download**: 10 MB range requests (like yt-dlp), audio and video in parallel.
- **Muxing**, written in Go:
  - `mp4` / `m4a`: progressive MP4 with moov at the start (h264/av1 + aac)
  - `webm`: vp9/av1 + opus
  - `mkv` / `mka`: any combination

### Limitations

- No transcoding (e.g. mp3): streams are copied as they are.
- Private, age-restricted or members-only videos are not supported (they need login).
- When YouTube changes something (client, player), the binary needs an update: the places
  to touch are the client configuration in `cmd/ytsel/youtube.go` and the solver in
  `cmd/ytsel/solver/` (update it with the `yt-dlp-ejs` version used by the latest yt-dlp).

---

## Italiano

Un solo eseguibile statico (~17 MB, Go, nessuna dipendenza) per scaricare video YouTube
scegliendo da tastiera risoluzione, codec, lingua dell'audio e contenitore.

Default: **1080p · H.264 · AAC · MP4 · audio in italiano** (se il video ha tracce doppiate,
altrimenti la traccia originale).

Non installa né scarica nulla oltre al video: niente yt-dlp, ffmpeg o runtime JavaScript.
Pensato per i server senza interfaccia grafica che non si vogliono sporcare.

### Funzionalità

- TUI interattiva: risoluzione, codec video (h264 / vp9 / av1), lingua audio,
  codec audio (aac / opus), contenitore; mostra gli stream esatti e le dimensioni
- Modalità non interattiva (`-y`) per gli script
- Download solo audio (m4a / webm / mka)
- Download a blocchi in parallelo (veloce, senza throttling)
- Unione audio/video scritta in Go puro, senza ffmpeg

### Installazione

Compilalo con Go:

```sh
go install github.com/MazzMat/ytsel-youtube-downloader/cmd/ytsel@latest
```

oppure cross-compila tutte le piattaforme con Docker (senza Go installato):

```sh
./build.sh          # -> dist/ytsel-{linux,darwin}-{amd64,arm64}
```

### Uso

```sh
ytsel https://youtu.be/XXXX                    # TUI
ytsel -o ~/video https://youtu.be/XXXX         # cartella di destinazione
ytsel -y https://youtu.be/XXXX                 # niente TUI, usa i default
ytsel -res 2160 -vcodec vp9 -format mkv https://youtu.be/XXXX
ytsel -lang en https://youtu.be/XXXX           # audio in inglese se disponibile
ytsel -list https://youtu.be/XXXX              # elenca tutti gli stream
```

Tasti: `↑/↓` campo · `←/→` valore · `Invio` scarica · `q` esci.

### Come funziona

- **Estrazione**: chiama l'API InnerTube di YouTube come client "TV Samsung", lo stesso
  usato di default da yt-dlp (non richiede PO token).
- **Challenge JS**: YouTube offusca gli URL degli stream (parametro `n`). Il binario incorpora
  il solver ufficiale di yt-dlp ([yt-dlp/ejs](https://github.com/yt-dlp/ejs)) e lo esegue con
  [goja](https://github.com/dop251/goja), un motore JavaScript in Go puro. La risoluzione
  richiede 10-25 s, ma parte in background mentre scegli il formato.
- **Download**: richieste a blocchi da 10 MB (come yt-dlp), audio e video in parallelo.
- **Merge**, scritto in Go:
  - `mp4` / `m4a`: MP4 progressivo con moov in testa (h264/av1 + aac)
  - `webm`: vp9/av1 + opus
  - `mkv` / `mka`: qualsiasi combinazione

### Limiti

- Niente conversioni (es. mp3): i flussi vengono copiati così come sono.
- Video privati, con limite d'età o riservati ai membri non sono supportati (serve login).
- Se YouTube cambia qualcosa (client, player), va aggiornato il binario: i punti da toccare
  sono la configurazione del client in `cmd/ytsel/youtube.go` e il solver in
  `cmd/ytsel/solver/` (da aggiornare con la versione di `yt-dlp-ejs` usata dall'ultimo yt-dlp).

---

## License / Licenza

[GPL-3.0](LICENSE)

Third-party components / Componenti di terze parti:
[yt-dlp/ejs](https://github.com/yt-dlp/ejs) (Unlicense, embedded in `cmd/ytsel/solver/`),
[goja](https://github.com/dop251/goja), [mp4ff](https://github.com/Eyevinn/mp4ff),
[Bubble Tea](https://github.com/charmbracelet/bubbletea) (MIT).

This tool is meant for downloading content you have the right to download.
Questo strumento è pensato per scaricare contenuti che hai il diritto di scaricare.
