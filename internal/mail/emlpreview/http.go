package emlpreview

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Register mounts uploads and the three disk routes on the reader's guarded
// mux. No route accepts a path or honors allow_remote, including when set to 1.
func Register(mux *http.ServeMux, s *Service) {
	mux.HandleFunc("POST /eml-preview/upload", s.upload)
	// A subtree dispatcher rejects raw traversal before ServeMux can clean it
	// when used directly; Register also rejects encoded path components below.
	mux.Handle("GET /eml-preview/", s)
}

// ServeHTTP serves only exact Stage 5 paths. It never lists directories.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	privateHeaders(w)
	if !s.config.Enabled {
		disabled(w)
		return
	}
	if r.Method != "GET" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parts := strings.Split(r.URL.EscapedPath(), "/")
	if len(parts) < 4 || parts[1] != "eml-preview" || !noncePattern.MatchString(parts[2]) {
		http.NotFound(w, r)
		return
	}
	page := len(parts) == 4 && parts[3] == ""
	if !page && (len(parts) != 5 || (parts[3] != "inline" && parts[3] != "attachment")) {
		http.NotFound(w, r)
		return
	}
	dir, m, err := s.open(parts[2])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer dir.Close()
	if page {
		f, err := openRegular(dir, "body.html")
		if err != nil {
			logFailure("read body", err)
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, hardLimit*8+1))
		if err != nil || int64(len(b)) > hardLimit*8 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", DocumentPolicy)
		_, _ = io.WriteString(w, render(m, string(b)))
		return
	}
	id, err := url.PathUnescape(parts[4])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var file, filename, ct, disposition string
	if parts[3] == "inline" {
		for _, p := range m.Inline {
			if p.CID == id {
				file, ct = p.File, p.ContentType
				break
			}
		}
		disposition = "inline"
	} else {
		if id == "source" {
			file, filename, ct = "source.eml", m.Filename, "message/rfc822"
		} else {
			index, e := strconv.Atoi(id)
			if e == nil && index >= 0 && strconv.Itoa(index) == id && index < len(m.Attachments) {
				a := m.Attachments[index]
				file, filename, ct = a.File, a.Filename, a.ContentType
			}
		}
		disposition = "attachment"
		if rasterTypes[mediaType(ct)] {
			disposition = "inline"
		}
	}
	if file == "" {
		http.NotFound(w, r)
		return
	}
	f, err := openRegular(dir, file)
	if err != nil {
		logFailure("open product", err)
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", mediaType(ct))
	if parts[3] == "attachment" {
		// Always supply RFC 5987 encoding, including for ASCII display names.
		disposition += "; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(filename), "+", "%20")
	}
	w.Header().Set("Content-Disposition", disposition)
	if _, err = io.Copy(w, f); err != nil {
		logFailure("stream product", err)
	}
}

func (s *Service) upload(w http.ResponseWriter, r *http.Request) {
	privateHeaders(w)
	if !s.config.Enabled {
		disabled(w)
		return
	}
	var raw []byte
	filename := ""
	files := 0
	// Bound the whole request too, so arbitrary form fields cannot bypass the
	// resource cap. This reader never spools multipart data to a temporary file.
	r.Body = http.MaxBytesReader(w, r.Body, s.config.MaxBytes+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "multipart eml required", 400)
		return
	}
	for {
		part, e := mr.NextRawPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(e, &tooLarge) {
				http.Error(w, "upload too large", 413)
			} else {
				http.Error(w, "invalid multipart", 400)
			}
			return
		}
		// Read the raw disposition filename: multipart.FileName applies Base,
		// while the display contract removes both sorts of path separator.
		_, params, e := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if e != nil || part.FormName() != "eml" || params["filename"] == "" || files != 0 {
			http.Error(w, "one eml file required", 400)
			return
		}
		files++
		filename = params["filename"]
		raw, e = io.ReadAll(io.LimitReader(part, s.config.MaxBytes+1))
		if int64(len(raw)) > s.config.MaxBytes {
			http.Error(w, "upload too large", 413)
			return
		}
		if e != nil {
			http.Error(w, "invalid multipart", 400)
			return
		}
	}
	if files != 1 || len(raw) == 0 {
		http.Error(w, "nonempty eml required", 400)
		return
	}
	if archiveInput(filename, raw) {
		http.Error(w, "eml files only", 415)
		return
	}
	if !strings.HasSuffix(strings.ToLower(filename), ".eml") {
		http.Error(w, "eml files only", 415)
		return
	}
	nonce, m, err := s.build(raw, filename)
	if err != nil {
		logFailure("build", err)
		http.Error(w, "preview unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(struct {
		Address   string `json:"address"`
		Nonce     string `json:"nonce"`
		ExpiresAt string `json:"expires_at"`
	}{"/eml-preview/" + nonce + "/", nonce, m.ExpiresAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
}
func privateHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", FilePolicy)
}
func disabled(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(503)
	_, _ = fmt.Fprintln(w, `{"status":"DISABLED"}`)
}

// This is the raster-only subset in handler/mail_file_response.go. SVG and
// other active types always download, even with Sec-Fetch-Dest: image.
var rasterTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/avif": true, "image/bmp": true, "image/x-icon": true, "image/vnd.microsoft.icon": true}

func mediaType(ct string) string {
	m, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return "application/octet-stream"
	}
	if m == "image/jpg" {
		return "image/jpeg"
	}
	return m
}
