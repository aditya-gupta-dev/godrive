# godrive

Google Drive in your terminal, written in Go with [Charm](https://charm.land).

![Browsing Drive while a video uploads](screenshot.png)

- Browse My Drive, shared files and shared drives
- Upload files and folders with live progress, speed and time left: `godrive upload photo.jpg --to Photos/2024`
- Uploads carry on after a dropped connection
- Download files, with Google Docs, Sheets and Slides converted to PDF or Excel
- Search, create folders, rename, move and trash
- Independent packages: `upload`, `download`, `drive`, `googleauth`, `picker` and `meter` each work on their own in any Go project
