package ingestchain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	mimemultipart "mime/multipart"
	"strings"
	"time"

	readermessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	gomessage "github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
	"github.com/emersion/go-message/textproto"
)

// Attachment uses the reference subject metadata fields. Inline is retained
// for the sink's MIME decisions, but the reference JSON has no inline key.
type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	ContentID   string `json:"content_id,omitempty"`
	FileID      string `json:"file_id,omitempty"`
	FilePath    string `json:"file_path,omitempty"`
	Inline      bool   `json:"-"`
	Data        []byte `json:"-"`
}

type parsedMail struct {
	headers          readermessage.SyncHeaders
	dateStr, replyTo string
	text, html       string
	attachments      []Attachment
	err              error
}

// parseArchive uses go-message directly: ParseMessage would unconditionally
// write reader BlobStore raw bytes and require a reader-local database ID.
func parseArchive(raw []byte) parsedMail {
	p := parsedMail{headers: readermessage.ParseSyncHeaders(raw)}
	entity, err := gomessage.Read(bytes.NewReader(raw))
	p.err = err
	if entity == nil {
		p.text = string(raw)
		return p
	}
	h := mail.Header{Header: entity.Header}
	_, p.dateStr = parseDate(h.Get("Date"))
	if p.dateStr != "" {
		if _, err := h.Date(); err != nil {
			p.err = errors.Join(p.err, fmt.Errorf("parse date: %w", err))
		}
	}
	if values, err := h.AddressList("Reply-To"); err == nil && len(values) > 0 {
		p.replyTo = lower(values[0].Address)
	}
	b := p.walk(entity, 0, nil)
	p.text, p.html = b.text, b.html
	if p.html == "" && p.text != "" {
		escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
		p.html = "<pre>" + escape.Replace(p.text) + "</pre>"
	}
	return p
}

type bodyParts struct {
	text, html string
	present    bool
}

func (p *parsedMail) walk(e *gomessage.Entity, depth int, encoded *countingReader) bodyParts {
	if depth > 32 {
		p.err = errors.Join(p.err, errors.New("MIME nesting exceeds 32"))
		return bodyParts{}
	}
	ct, params, ctErr := e.Header.ContentType()
	disp, dp, dispErr := e.Header.ContentDisposition()
	if e.Header.Get("Content-Disposition") != "" && dispErr != nil {
		p.err = errors.Join(p.err, fmt.Errorf("parse disposition: %w", dispErr))
	}
	if ctErr != nil {
		p.err = errors.Join(p.err, ctErr)
	}
	name := dp["filename"]
	if name == "" {
		name = params["name"]
	}
	isFile := disp == "attachment" || name != "" || (!strings.HasPrefix(ct, "text/") && !strings.HasPrefix(ct, "multipart/"))
	if isFile {
		data, err := io.ReadAll(e.Body)
		p.err = errors.Join(p.err, err)
		if name == "" {
			name = fmt.Sprintf("attachment-%d", len(p.attachments)+1)
		}
		size := int64(len(data))
		if encoded != nil {
			// Reference parse.go:156–160 counts the multipart.Part stream,
			// before go-message's transfer decoder, not the saved file.
			size = encoded.n
		}
		p.attachments = append(p.attachments, Attachment{Filename: name, ContentType: ct, Size: size, ContentID: strings.Trim(e.Header.Get("Content-ID"), "<>"), Inline: disp == "inline", Data: data})
		return bodyParts{}
	}
	if strings.HasPrefix(ct, "multipart/") {
		// Reference parse.go:122 uses mime/multipart.NextPart. It preserves
		// base64 bytes but transparently decodes quoted-printable. Construct
		// go-message entities here so the counter wraps that exact layer.
		mr := mimemultipart.NewReader(e.Body, params["boundary"])
		var result bodyParts
		for {
			partReader, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				p.err = errors.Join(p.err, err)
			}
			if partReader == nil {
				break
			}
			var header textproto.Header
			for key, values := range partReader.Header {
				for _, value := range values {
					header.Add(key, value)
				}
			}
			counter := &countingReader{r: partReader}
			child, err := gomessage.New(gomessage.Header{Header: header}, counter)
			p.err = errors.Join(p.err, err)
			if child == nil {
				break
			}
			part := p.walk(child, depth+1, counter)
			if ct == "multipart/alternative" {
				// Alternatives replace the whole representation, including its
				// absent text or HTML body. Attachments remain downloadable.
				if part.present {
					result = part
				}
			} else {
				result.present = result.present || part.present
				result.text = joinBody(result.text, part.text)
				result.html = joinBody(result.html, part.html)
			}
		}
		return result
	}
	data, err := io.ReadAll(e.Body)
	p.err = errors.Join(p.err, err)
	if ct == "text/html" {
		return bodyParts{html: string(data), present: true}
	}
	return bodyParts{text: string(data), present: true}
}

func joinBody(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n" + b
}

func sendDate(p parsedMail, receipt time.Time) time.Time {
	if !p.headers.Date.IsZero() {
		return p.headers.Date
	}
	return receipt
}

// parseDate replicates reference internal/mail/parse.go:199–213, including
// formatting the parsed zone before returning a time in the process zone.
func parseDate(s string) (time.Time, string) {
	if s == "" {
		return time.Time{}, ""
	}
	layouts := []string{
		time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822,
		"Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700",
		time.RFC3339,
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
			return t.Local(), t.Format("2006-01-02 15:04:05")
		}
	}
	return time.Time{}, strings.TrimSpace(s)
}

// countingReader replicates reference internal/mail/parse.go:247–255.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
