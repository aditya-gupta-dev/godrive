# godrive

Google Drive in your terminal, written in Go with [Charm](https://charm.land).

![Browsing Drive while a video uploads](screenshot.png)

- Browse My Drive, shared files and shared drives
- Folders you have opened before show instantly, and only changed ones are loaded again
- Upload files and folders with live progress, speed and time left, even across dropped connections
- Download files, with Google Docs, Sheets and Slides converted to PDF or Excel
- Search, create folders, rename, move and trash
- Independent packages: `upload`, `download`, `drive`, `googleauth`, `cache`, `picker` and `meter` each work on their own in any Go project

```
godrive                                    browse
godrive list Photos/2024                   list a folder
godrive upload cat.jpg --to Photos/2024    upload files, or folders with -r
godrive download Photos/2024/cat.jpg       download files
godrive help                               everything else
```

## Install

Linux, macOS and FreeBSD:

```
curl -fsSL https://raw.githubusercontent.com/aditya-gupta-dev/godrive/main/install.sh | sh
```

Windows, in PowerShell:

```
irm https://raw.githubusercontent.com/aditya-gupta-dev/godrive/main/install.ps1 | iex
```

Without a network, from a copy of this repository, if you have Go and have run `go mod download` before:

```
sh install-offline.sh                                          # Linux, macOS and FreeBSD
powershell -ExecutionPolicy Bypass -File install-offline.ps1   # Windows
```
