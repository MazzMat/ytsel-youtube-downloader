# ytsel — YouTube downloader

**[English](#english) · [Italiano](#italiano)**

---

## English

A single static executable (~17 MB, Go, zero dependencies) for Linux, macOS and Windows to download YouTube videos,
picking resolution, codecs, audio language and container with the keyboard.

Defaults: **1080p · H.264 · AAC · MP4 · Italian audio** (when the video has dubbed tracks,
otherwise the original track).

It doesn't install or download anything except the video itself: no yt-dlp, no ffmpeg,
no JavaScript runtime. Made for headless servers you don't want to clutter.

### Features

- Interactive TUI: resolution, video codec (h264 / vp9 / av1), audio language,
  audio codec (aac / opus), container; shows the exact streams and sizes
- Web GUI (`-gui`): the same choices in the browser, with a download queue,
  live progress and cancel; works on remote servers through an SSH tunnel
- Cancelling (Ctrl+C or the GUI's Cancel button) removes all temporary files
- Non-interactive mode (`-y`) for scripts
- Audio-only downloads (m4a / webm / mka)
- Parallel, chunked downloads (fast, no throttling)
- Audio/video merging written in pure Go, no ffmpeg needed

### Download

Prebuilt binaries for Linux, macOS and Windows (amd64 / arm64) are on the
[Releases page](https://github.com/MazzMat/ytsel-youtube-downloader/releases/latest). Example for a Linux x86-64 server:

```sh
curl -LO https://github.com/MazzMat/ytsel-youtube-downloader/releases/latest/download/ytsel-linux-amd64
chmod +x ytsel-linux-amd64
```

On macOS, if Gatekeeper blocks the binary: `xattr -d com.apple.quarantine ytsel-darwin-*`.
Checksums are in `SHA256SUMS`.

### Install

Or build it with Go:

```sh
go install github.com/MazzMat/ytsel-youtube-downloader/cmd/ytsel@latest
```

or cross-compile all targets with Docker (no local Go needed):

```sh
./build.sh          # -> dist/ytsel-{linux,darwin,windows}-{amd64,arm64}[.exe]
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

### Web GUI

```sh
ytsel -gui                     # starts a local web server and opens the browser
ytsel -gui -o ~/videos         # files go to ~/videos
```

The page is embedded in the binary. Paste a URL, pick the streams, click Download:
downloads are queued and run one at a time; each one can be cancelled (its partial
files are deleted). The download list lives in memory only: nothing is written to disk
besides the videos, and it's gone when ytsel is closed.

On a headless server, run it there and tunnel the port from your computer:

```sh
ssh -L 8765:localhost:8765 myserver    # then, on the server:
ytsel -gui -no-browser -o ~/videos     # open the printed link on your computer
```

The server listens on `127.0.0.1:8765` only (change it with `-listen`), and every
request needs the random token contained in the printed link.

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

Un solo eseguibile statico (~17 MB, Go, nessuna dipendenza) per Linux, macOS e Windows per scaricare video YouTube
scegliendo da tastiera risoluzione, codec, lingua dell'audio e contenitore.

Default: **1080p · H.264 · AAC · MP4 · audio in italiano** (se il video ha tracce doppiate,
altrimenti la traccia originale).

Non installa né scarica nulla oltre al video: niente yt-dlp, ffmpeg o runtime JavaScript.
Pensato per i server senza interfaccia grafica che non si vogliono sporcare.

### Funzionalità

- TUI interattiva: risoluzione, codec video (h264 / vp9 / av1), lingua audio,
  codec audio (aac / opus), contenitore; mostra gli stream esatti e le dimensioni
- Interfaccia web (`-gui`): le stesse scelte nel browser, con coda dei download,
  avanzamento in tempo reale e annullamento; funziona sui server remoti tramite tunnel SSH
- L'annullamento (Ctrl+C o il pulsante Annulla della GUI) cancella tutti i file temporanei
- Modalità non interattiva (`-y`) per gli script
- Download solo audio (m4a / webm / mka)
- Download a blocchi in parallelo (veloce, senza throttling)
- Unione audio/video scritta in Go puro, senza ffmpeg

### Download

I binari già compilati per Linux, macOS e Windows (amd64 / arm64) sono nella
[pagina delle release](https://github.com/MazzMat/ytsel-youtube-downloader/releases/latest). Esempio per un server Linux x86-64:

```sh
curl -LO https://github.com/MazzMat/ytsel-youtube-downloader/releases/latest/download/ytsel-linux-amd64
chmod +x ytsel-linux-amd64
```

Su macOS, se Gatekeeper blocca il binario: `xattr -d com.apple.quarantine ytsel-darwin-*`.
I checksum sono in `SHA256SUMS`.

### Installazione

Oppure compilalo con Go:

```sh
go install github.com/MazzMat/ytsel-youtube-downloader/cmd/ytsel@latest
```

oppure cross-compila tutte le piattaforme con Docker (senza Go installato):

```sh
./build.sh          # -> dist/ytsel-{linux,darwin,windows}-{amd64,arm64}[.exe]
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

### Interfaccia web

```sh
ytsel -gui                     # avvia un server web locale e apre il browser
ytsel -gui -o ~/video          # i file vanno in ~/video
```

La pagina è incorporata nel binario. Incolli l'URL, scegli gli stream e premi Scarica:
i download vanno in coda e partono uno alla volta; ognuno si può annullare (i file
parziali vengono cancellati). La lista dei download sta solo in memoria: su disco non
viene scritto nulla oltre ai video, e sparisce quando chiudi ytsel.

Su un server senza interfaccia grafica, avvialo lì e porta la porta sul tuo computer:

```sh
ssh -L 8765:localhost:8765 mioserver   # poi, sul server:
ytsel -gui -no-browser -o ~/video      # apri sul tuo computer il link stampato
```

Il server ascolta solo su `127.0.0.1:8765` (si cambia con `-listen`) e ogni richiesta
richiede il codice casuale contenuto nel link stampato.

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

[AGPL-3.0](LICENSE)

Third-party components / Componenti di terze parti:
[yt-dlp/ejs](https://github.com/yt-dlp/ejs) (Unlicense, embedded in `cmd/ytsel/solver/`),
[goja](https://github.com/dop251/goja), [mp4ff](https://github.com/Eyevinn/mp4ff),
[Bubble Tea](https://github.com/charmbracelet/bubbletea) (MIT).

This tool is meant for downloading content you have the right to download.
Questo strumento è pensato per scaricare contenuti che hai il diritto di scaricare.
