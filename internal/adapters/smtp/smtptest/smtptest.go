// Package smtptest is a small SMTP server for tests. It runs in the test process.
// It records the messages that it accepts, and it can answer with the replies that
// a test gives. The tests of the SMTP adapter use it to give the replies that a
// container of a real server cannot give.
package smtptest

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
)

// Message is a message that the server accepted.
type Message struct {
	From string
	To   []string
	Raw  []byte
}

// Options set the behavior of the server. A hook returns a full reply line, for
// example "550 5.1.1 text", or an empty text for the normal reply.
type Options struct {
	// Greeting replaces the greeting line, for example "421 busy".
	Greeting string
	// TLS is the config of the server certificate. With it, the server offers
	// STARTTLS. With ImplicitTLS it serves TLS from the start.
	TLS         *tls.Config
	ImplicitTLS bool
	// Username and Password turn on the AUTH PLAIN check. The server asks for
	// authentication before MAIL.
	Username, Password string
	// Size is the value of the SIZE extension. 0 means no SIZE extension.
	Size int
	// Mail, Rcpt, Data, and End give the reply for the command. Rcpt gets the
	// address, and End gets the whole message.
	Mail func(from string) string
	// Auth gives the reply for AUTH. The text "RESET" closes the connection.
	Auth func() string
	Rcpt func(to string) string
	Data func() string
	End  func(raw []byte) string
	// ResetAfterGreeting closes the connection after the greeting.
	ResetAfterGreeting bool
	// Stall makes the server read the commands and give no answer, also no
	// greeting.
	Stall bool
}

// Server is a running test server.
type Server struct {
	opts Options
	l    net.Listener

	mu       sync.Mutex
	messages []Message
	conns    map[net.Conn]struct{}
	wg       sync.WaitGroup
}

// Start starts a server on a free local port. The cleanup of t stops it.
func Start(t testing.TB, opts Options) *Server {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("smtptest: listen: %v", err)
	}
	if opts.ImplicitTLS {
		l = tls.NewListener(l, opts.TLS)
	}
	s := &Server{opts: opts, l: l, conns: map[net.Conn]struct{}{}}
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(s.Close)
	return s
}

// Addr returns the host and the port of the server.
func (s *Server) Addr() (string, int) {
	a := s.l.Addr().(*net.TCPAddr)
	return a.IP.String(), a.Port
}

// Messages returns the messages that the server accepted.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages...)
}

// SetStall changes the stall mode of new connections.
func (s *Server) SetStall(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.Stall = v
}

// Close stops the server and closes the connections.
func (s *Server) Close() {
	_ = s.l.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.l.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(c)
			_ = c.Close()
			s.mu.Lock()
			delete(s.conns, c)
			s.mu.Unlock()
		}()
	}
}

func (s *Server) options() Options {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opts
}

type session struct {
	conn net.Conn
	r    *bufio.Reader
	w    *bufio.Writer
	tls  bool
	auth bool
	from string
	to   []string
}

func (ss *session) reply(line string) {
	_, _ = ss.w.WriteString(line + "\r\n")
	_ = ss.w.Flush()
}

func (s *Server) serve(c net.Conn) {
	o := s.options()
	ss := &session{conn: c, r: bufio.NewReader(c), w: bufio.NewWriter(c), tls: o.ImplicitTLS}
	if o.Stall {
		_, _ = io.Copy(io.Discard, c)
		return
	}
	greeting := "220 smtptest ready"
	if o.Greeting != "" {
		greeting = o.Greeting
	}
	ss.reply(greeting)
	if o.ResetAfterGreeting || strings.HasPrefix(greeting, "4") || strings.HasPrefix(greeting, "5") {
		return
	}
	for {
		line, err := ss.r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			s.ehlo(ss, o)
		case "STARTTLS":
			if o.TLS == nil || ss.tls {
				ss.reply("502 5.5.1 not available")
				continue
			}
			ss.reply("220 2.0.0 go ahead")
			tc := tls.Server(c, o.TLS)
			if err := tc.HandshakeContext(context.Background()); err != nil {
				return
			}
			ss.conn, ss.r, ss.w, ss.tls = tc, bufio.NewReader(tc), bufio.NewWriter(tc), true
		case "AUTH":
			s.authenticate(ss, o, arg)
		case "MAIL":
			if o.Username != "" && !ss.auth {
				ss.reply("530 5.7.0 authentication required")
				continue
			}
			from := between(arg)
			if o.Mail != nil {
				if r := o.Mail(from); r != "" {
					ss.reply(r)
					continue
				}
			}
			ss.from, ss.to = from, nil
			ss.reply("250 2.1.0 ok")
		case "RCPT":
			to := between(arg)
			if o.Rcpt != nil {
				if r := o.Rcpt(to); r != "" {
					ss.reply(r)
					continue
				}
			}
			ss.to = append(ss.to, to)
			ss.reply("250 2.1.5 ok")
		case "DATA":
			if o.Data != nil {
				if r := o.Data(); r != "" {
					ss.reply(r)
					continue
				}
			}
			ss.reply("354 end data with <CR><LF>.<CR><LF>")
			raw, err := readData(ss.r)
			if err != nil {
				return
			}
			if o.End != nil {
				if r := o.End(raw); r != "" {
					ss.reply(r)
					continue
				}
			}
			s.mu.Lock()
			s.messages = append(s.messages, Message{From: ss.from, To: ss.to, Raw: raw})
			s.mu.Unlock()
			ss.reply("250 2.0.0 queued")
		case "RSET", "NOOP":
			ss.reply("250 2.0.0 ok")
		case "QUIT":
			ss.reply("221 2.0.0 bye")
			return
		default:
			ss.reply("502 5.5.2 command not recognized")
		}
	}
}

func (s *Server) ehlo(ss *session, o Options) {
	lines := []string{"smtptest"}
	if o.TLS != nil && !ss.tls {
		lines = append(lines, "STARTTLS")
	}
	if o.Size > 0 {
		lines = append(lines, fmt.Sprintf("SIZE %d", o.Size))
	}
	if o.Username != "" {
		lines = append(lines, "AUTH PLAIN")
	}
	lines = append(lines, "8BITMIME")
	for i, l := range lines {
		sep := "-"
		if i == len(lines)-1 {
			sep = " "
		}
		_, _ = ss.w.WriteString("250" + sep + l + "\r\n")
	}
	_ = ss.w.Flush()
}

func (s *Server) authenticate(ss *session, o Options, arg string) {
	if o.Auth != nil {
		switch r := o.Auth(); r {
		case "":
		case "RESET":
			_ = ss.conn.Close()
			return
		default:
			ss.reply(r)
			return
		}
	}
	mech, initial, _ := strings.Cut(arg, " ")
	if !strings.EqualFold(mech, "PLAIN") || o.Username == "" {
		ss.reply("504 5.5.4 mechanism not supported")
		return
	}
	if initial == "" {
		ss.reply("334 ")
		line, err := ss.r.ReadString('\n')
		if err != nil {
			return
		}
		initial = strings.TrimSpace(line)
	}
	raw, err := base64.StdEncoding.DecodeString(initial)
	parts := strings.Split(string(raw), "\x00")
	if err != nil || len(parts) != 3 || parts[1] != o.Username || parts[2] != o.Password || !ss.tls {
		ss.reply("535 5.7.8 authentication failed")
		return
	}
	ss.auth = true
	ss.reply("235 2.7.0 ok")
}

// between returns the text between the first "<" and the last ">" of an
// argument like "FROM:<a@b>".
func between(arg string) string {
	i, j := strings.IndexByte(arg, '<'), strings.LastIndexByte(arg, '>')
	if i < 0 || j < i {
		return ""
	}
	return arg[i+1 : j]
}

// readData reads the lines of a DATA command up to the line with one dot, and
// removes the dot stuffing.
func readData(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line == ".\r\n" {
			return out, nil
		}
		line = strings.TrimPrefix(line, ".")
		out = append(out, line...)
	}
}
