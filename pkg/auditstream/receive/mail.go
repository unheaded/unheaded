// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strings"
	"time"

	"unheaded/pkg/auditstream/disk"
)

// Mail is the receiver's own login at a mail relay. The code is a small copy of
// cmd/alert-mailer's smtp.go, whose sender is in a main package.
type Mail struct {
	Relay        string   `json:"relay"` // host:port, STARTTLS
	User         string   `json:"user"`
	PasswordFile string   `json:"password_file"` // read at each send
	From         string   `json:"from"`
	To           []string `json:"to"`
	// Plain leaves STARTTLS out: only for a relay on this host, and without a login.
	Plain bool `json:"plain"`

	timeout time.Duration
	tls     *tls.Config // of a test
}

var (
	emailRE    = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
	hostPortRE = regexp.MustCompile(`^[A-Za-z0-9.-]+:[0-9]{1,5}$`)
)

func (m *Mail) check() error {
	var errs []error
	if !hostPortRE.MatchString(m.Relay) {
		errs = append(errs, fmt.Errorf("mail.relay %q: want host:port", m.Relay))
	}
	if len(m.To) == 0 {
		errs = append(errs, errors.New("mail.to: at least one address"))
	}
	for _, a := range append([]string{m.From}, m.To...) {
		if !emailRE.MatchString(a) {
			errs = append(errs, fmt.Errorf("mail: %q is no address", a))
		}
	}
	if (m.User == "") != (m.PasswordFile == "") {
		errs = append(errs, errors.New("mail: user and password_file go together"))
	}
	if m.Plain && m.User != "" {
		errs = append(errs, errors.New("mail: a login over a plain connection gives the password away"))
	}
	return errors.Join(errs...)
}

// RefusedMail is what the relay said of the text of one mail. Another may pass.
type RefusedMail struct{ Err error }

func (r *RefusedMail) Error() string { return "the relay refuses this mail: " + r.Err.Error() }

// again is when to try the same mail again: soon if the relay says that it may
// take it later (4xx).
func (r *RefusedMail) again() time.Duration {
	if e := (*textproto.Error)(nil); errors.As(r.Err, &e) && e.Code/100 == 4 {
		return delayedFor
	}
	return refusedFor
}

func (r *RefusedMail) Unwrap() error { return r.Err }

// refused tells an answer of the relay from a connection that broke.
func refused(err error) error {
	if e := (*textproto.Error)(nil); errors.As(err, &e) {
		return &RefusedMail{err}
	}
	return err
}

// Send submits one mail.
func (m *Mail) Send(msg Message) error {
	timeout := m.timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	host, _, err := net.SplitHostPort(m.Relay)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", m.Relay, timeout)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = c.Close() }()
	if !m.Plain {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("%s does not offer STARTTLS", m.Relay)
		}
		// The relay is somebody else's: 1.2 at least, Go's groups, hybrids first.
		cfg := m.tls.Clone()
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12} // tls-unobserved: the receiver serves no metrics
		}
		cfg.ServerName = host
		if err := c.StartTLS(cfg); err != nil {
			return err
		}
	}
	if m.User != "" {
		pass, err := disk.ReadPath(m.PasswordFile, 1<<20)
		if err != nil {
			return fmt.Errorf("the relay's password: %w", err)
		}
		if err := c.Auth(smtp.PlainAuth("", m.User, strings.TrimSpace(string(pass)), host)); err != nil {
			return err
		}
	}
	if err := c.Mail(m.From); err != nil {
		return err
	}
	// One address the relay refuses for good does not keep the mail from the
	// others; it is named in what they get.
	var no []string
	for _, t := range m.To {
		err := c.Rcpt(t)
		if e := (*textproto.Error)(nil); errors.As(err, &e) && e.Code/100 == 5 && len(no) < len(m.To)-1 {
			no = append(no, t)
			continue
		}
		if err != nil {
			return err
		}
	}
	if len(no) > 0 {
		msg.Body += "\nThe relay refused to take this mail for " + strings.Join(no, ", ") + ".\n"
	}
	w, err := c.Data()
	if err != nil {
		return refused(err)
	}
	if _, err := w.Write(m.format(msg, time.Now())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return refused(err)
	}
	// The relay has taken it. What it says to QUIT is not about the mail.
	_ = c.Quit()
	return nil
}

func (m *Mail) format(msg Message, now time.Time) []byte {
	subject := strings.Join(strings.Fields(msg.Subject), " ")
	var id [12]byte
	_, _ = rand.Read(id[:])
	domain := m.From[strings.LastIndexByte(m.From, '@')+1:]
	var b strings.Builder
	fmt.Fprintf(&b, "From: Audit receiver <%s>\r\n", m.From)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(m.To, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&b, "Date: %s\r\n", now.Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(id[:]), domain)
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\nAuto-Submitted: auto-generated\r\n\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(msg.Body, "\r\n", "\n"), "\n", "\r\n"))
	return []byte(b.String())
}
