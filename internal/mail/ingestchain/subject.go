package ingestchain

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	readermessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
)

// SubjectDoc preserves the reference's JSON fields and their declaration
// order. TagKey is deliberately absent: the Python consumer owns tagging.
type SubjectDoc struct {
	EmailDir       string       `json:"email_dir"`
	EmailID        string       `json:"email_id"`
	QQEmailID      string       `json:"qq_email_id"`
	EmailUser      string       `json:"email_user"`
	Path           string       `json:"path"`
	Subject        string       `json:"subject"`
	From           string       `json:"from"`
	Frm            string       `json:"frm_"`
	FromDomain     string       `json:"from_domain"`
	Carrier        string       `json:"carrier"`
	To             []string     `json:"to"`
	Cc             []string     `json:"cc"`
	Bcc            []string     `json:"bcc"`
	ReplyTo        string       `json:"reply_to"`
	Date           string       `json:"date"`
	DateStr        string       `json:"date_str"`
	Timestamp      string       `json:"@timestamp"`
	HTMLFile       string       `json:"html_file"`
	Attachments    []Attachment `json:"attachments"`
	SubjectPath    string       `json:"subject_path"`
	ArchiveIndex   string       `json:"archive_index"`
	TraceID        string       `json:"trace_id"`
	IsException    bool         `json:"is_exception"`
	Err            string       `json:"err,omitempty"`
	AllNo          []string     `json:"all_no"`
	AllMailAddress []string     `json:"all_mail_address"`
}

// ArchiveIndexFor appends send YYYYMM even when the prefix is empty. Callers
// resolve missing send dates to receipt time before calling it.
func ArchiveIndexFor(prefix string, send time.Time) string { return prefix + send.Format("200601") }

var businessNumber = regexp.MustCompile(`\bCO[0-9A-Z][0-9A-Z\-]{3,}\b`)

func buildSubject(cfg Config, p parsedMail, qqid, dir, carrier string, date, now time.Time) SubjectDoc {
	namespace, _, hasAt := strings.Cut(cfg.Mailbox, "@")
	if !hasAt || namespace == "" {
		namespace = cfg.Mailbox
	}
	from := lower(p.headers.FromEmail)
	domain := ""
	if i := strings.LastIndexByte(from, '@'); i >= 0 {
		domain = from[i+1:]
	}
	d := SubjectDoc{EmailDir: dir, EmailID: qqid, QQEmailID: qqid, EmailUser: cfg.Mailbox, Path: dir,
		Subject: p.headers.Subject, From: from, Frm: from, FromDomain: domain, Carrier: carrier,
		To: addresses(p.headers.To), Cc: addresses(p.headers.CC), Bcc: addresses(p.headers.BCC), ReplyTo: p.replyTo,
		Date: date.Format(time.DateTime), DateStr: p.dateStr, Timestamp: now.Format(time.RFC3339), HTMLFile: qqid + ".html",
		Attachments: p.attachments, SubjectPath: dir + "/subject.json", ArchiveIndex: ArchiveIndexFor(cfg.IndexPrefix, date),
		// Reference internal/mail/message.go TraceID uses the portion before @,
		// then an underscore and qqid. Mailbox supplies that namespace here.
		TraceID: namespace + "_" + qqid, IsException: p.err != nil,
		AllNo: []string{}, AllMailAddress: uniqueStrings(append(append(append(addresses(p.headers.To), addresses(p.headers.CC)...), addresses(p.headers.BCC)...), from, p.replyTo))}
	if p.err != nil {
		d.Err = p.err.Error()
	}
	if d.Attachments == nil {
		d.Attachments = []Attachment{}
	}
	for _, value := range businessNumber.FindAllString(p.text+"\n"+p.html, -1) {
		found := false
		for _, prior := range d.AllNo {
			if prior == value {
				found = true
				break
			}
		}
		if !found {
			d.AllNo = append(d.AllNo, value)
		}
	}
	return d
}

func canonicalSubject(doc SubjectDoc) SubjectDoc {
	doc.EmailDir = ""
	doc.Path = ""
	doc.SubjectPath = ""
	doc.Timestamp = ""
	if len(doc.Attachments) > 0 {
		attachments := append([]Attachment(nil), doc.Attachments...)
		for i := range attachments {
			attachments[i].FilePath = ""
		}
		doc.Attachments = attachments
	}
	return doc
}

func hashSubject(doc SubjectDoc) (string, error) {
	encoded, err := json.Marshal(canonicalSubject(doc))
	if err != nil {
		return "", fmt.Errorf("marshal canonical subject: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}

func addresses(rs []readermessage.Recipient) []string {
	var out []string
	for _, r := range rs {
		out = append(out, lower(r.Email))
	}
	return out
}

func uniqueStrings(values []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, value := range values {
		value = lower(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}
