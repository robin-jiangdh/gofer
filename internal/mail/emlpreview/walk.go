package emlpreview

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"strings"
	"unicode"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	gomessage "github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
)

// Part is one transfer- and charset-decoded MIME leaf.
type Part struct {
	CID, Filename, ContentType string
	Data                       []byte
}

// Parsed contains transient MIME products. No product is imported into the reader.
type Parsed struct {
	Subject, From, Date, MessageID, QQEmailID, Text, HTML, Note string
	Inline, Attachments                                         []Part
}

type body struct {
	text, html string
	present    bool
}

// Walk traverses the go-message tree once, using Parse's alternative-last,
// mixed-concat and attachment-skip body rules, while also collecting files.
// An .eml has no mailbox epoch or UID: D-34 uses MessageID() and trimmed
// Get("X-QQ-Mid") with validity=0 and uid=0. QQEmailID is the fallback hash
// only without X-QQ-Mid; otherwise it is the X-QQ-Mid itself. D-22 is deferred.
// Malformed input and unknown charsets produce best-effort output plus a note.
func Walk(raw []byte) (p Parsed) {
	defer func() {
		if recover() != nil {
			p.Note = join(p.Note, "MIME parse panic")
			p.Text = string(raw)
			p.HTML = "<pre>" + html.EscapeString(p.Text) + "</pre>"
		}
	}()
	e, err := gomessage.Read(bytes.NewReader(raw))
	if err != nil {
		p.Note = err.Error()
	}
	if e == nil {
		h := message.ParseSyncHeaders(raw)
		p.MessageID = h.MessageID
		p.QQEmailID = message.QQEmailID(h.QQMid, h.MessageID, 0, 0)
		p.Text = string(raw)
		p.HTML = "<pre>" + html.EscapeString(p.Text) + "</pre>"
		return
	}
	h := mail.Header{Header: e.Header}
	p.MessageID, _ = h.MessageID()
	p.QQEmailID = message.QQEmailID(strings.TrimSpace(h.Get("X-QQ-Mid")), p.MessageID, 0, 0)
	p.Subject, err = h.Subject()
	if err != nil {
		p.Subject = message.DecodeHeader(h.Get("Subject"))
		p.Note = join(p.Note, err.Error())
	}
	from, err := h.AddressList("From")
	if err != nil {
		p.From = h.Get("From")
	} else {
		var a []string
		for _, v := range from {
			a = append(a, v.String())
		}
		p.From = strings.Join(a, ", ")
	}
	p.Date = h.Get("Date")
	b := walk(e, 0, &p)
	p.Text, p.HTML = b.text, b.html
	if p.HTML == "" && p.Text == "" && p.Note != "" {
		p.Text = string(raw)
	}
	if p.HTML == "" && p.Text != "" {
		p.HTML = "<pre>" + html.EscapeString(p.Text) + "</pre>"
	}
	return
}

func walk(e *gomessage.Entity, depth int, p *Parsed) body {
	if depth > 32 {
		p.Note = join(p.Note, "MIME nesting exceeds 32")
		return body{}
	}
	ct, params, err := e.Header.ContentType()
	if err != nil {
		p.Note = join(p.Note, err.Error())
	}
	disp, dp, err := e.Header.ContentDisposition()
	if err != nil && e.Header.Get("Content-Disposition") != "" {
		p.Note = join(p.Note, err.Error())
	}
	name := dp["filename"]
	if name == "" {
		name = params["name"]
	}
	cid := strings.Trim(strings.TrimSpace(e.Header.Get("Content-ID")), "<>")
	file := disp == "attachment" || name != "" || (!strings.HasPrefix(ct, "text/") && !strings.HasPrefix(ct, "multipart/"))
	if file {
		data, err := io.ReadAll(e.Body)
		if err != nil {
			p.Note = join(p.Note, err.Error())
		}
		part := Part{CID: cid, Filename: displayName(name), ContentType: ct, Data: data}
		if cid != "" {
			p.Inline = append(p.Inline, part)
		}
		// CID-only resources remain inline; explicit or named files are offered
		// as attachments too, even if the sender also gave them a Content-ID.
		if disp == "attachment" || name != "" || cid == "" {
			p.Attachments = append(p.Attachments, part)
		}
		return body{}
	}
	if strings.HasPrefix(ct, "multipart/") {
		mr := e.MultipartReader()
		result := body{}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				p.Note = join(p.Note, err.Error())
				if part == nil {
					break
				}
			}
			current := walk(part, depth+1, p)
			if ct == "multipart/alternative" {
				if current.present {
					result = current
				}
			} else {
				result.present = result.present || current.present
				result.text = join(result.text, current.text)
				result.html = join(result.html, current.html)
			}
		}
		return result
	}
	data, err := io.ReadAll(e.Body)
	if err != nil {
		p.Note = join(p.Note, err.Error())
	}
	// Text parts with CIDs still participate in BODY exactly as in Parse.
	if cid != "" {
		p.Inline = append(p.Inline, Part{CID: cid, ContentType: ct, Data: data})
	}
	if ct == "text/html" {
		return body{html: string(data), present: true}
	}
	return body{text: string(data), present: true}
}
func join(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n" + b
}

func displayName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func diskName(prefix string, n int) string { return fmt.Sprintf("%s-%d", prefix, n) }
