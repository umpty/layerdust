package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/umpty/layerdust/internal/plain"
)

const (
	connections    = 8
	sshConnections = 3
	dialTimeout    = 15 * time.Second
	messageLimit   = 1000
)

var (
	errNoDeadline = errors.New("a connection through ssh has no deadline")
	errSSH        = errors.New("ssh")
)

// transport returns what carries the requests, and the base that their addresses start with.
func (e Endpoint) transport() (*http.Transport, *url.URL) {
	carrier := &http.Transport{
		MaxConnsPerHost:       connections,
		MaxIdleConnsPerHost:   connections,
		DisableCompression:    true,
		TLSClientConfig:       e.secure,
		TLSHandshakeTimeout:   dialTimeout,
		ExpectContinueTimeout: 0,
	}
	dialer := &net.Dialer{Timeout: dialTimeout}
	base := &url.URL{Scheme: schemePlain, Host: "docker"}

	switch e.location.Scheme {
	case schemeUnix:
		carrier.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, schemeUnix, e.location.Path)
		}
	case schemeSSH:
		carrier.MaxConnsPerHost = sshConnections
		carrier.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialSSH(ctx, e.location)
		}
	default:
		carrier.Proxy = http.ProxyFromEnvironment
		carrier.DialContext = dialer.DialContext
		base.Host = e.location.Host
		base.Path = e.location.Path

		if e.secure != nil {
			base.Scheme = schemeSecure
		}
	}

	return carrier, base
}

// pipe is a connection to the daemon through the docker command on another machine.
type pipe struct {
	io.WriteCloser

	output  io.Reader
	fault   *head
	command *exec.Cmd
	close   sync.Once
	started bool
}

func dialSSH(ctx context.Context, location *url.URL) (net.Conn, error) {
	arguments := []string{"-T", "-o", fmt.Sprintf("ConnectTimeout=%d", int(dialTimeout.Seconds()))}
	if port := location.Port(); port != "" {
		arguments = append(arguments, "-p", port)
	}

	if user := location.User.Username(); user != "" {
		arguments = append(arguments, "-l", user)
	}

	arguments = append(arguments, "--", location.Hostname(), "docker", "system", "dial-stdio")

	//nolint:gosec // the host is a value of its own behind the end of the options
	command := exec.CommandContext(context.WithoutCancel(ctx), schemeSSH, arguments...)
	fault := &head{}
	command.Stderr = fault

	input, err := command.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
	}

	output, err := command.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
	}

	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
	}

	return &pipe{WriteCloser: input, output: output, fault: fault, command: command}, nil
}

// Read reads what the daemon answers. When ssh ends without any answer, its own message is the error.
func (p *pipe) Read(buffer []byte) (int, error) {
	count, err := p.output.Read(buffer)
	if count > 0 {
		p.started = true
	}

	if err != nil && !p.started {
		if closed := p.Close(); closed != nil {
			return count, closed
		}

		return count, fmt.Errorf("%w: %s", errSSH, p.fault.line())
	}

	//nolint:wrapcheck // the reader compares it with io.EOF
	return count, err
}

// Close ends the ssh command.
func (p *pipe) Close() error {
	p.close.Do(func() {
		// The connection is over whatever these say, and an earlier fault already ended the request.
		//nolint:errcheck // see above
		_ = errors.Join(p.WriteCloser.Close(), p.command.Process.Kill(), p.command.Wait())
	})

	return nil
}

// LocalAddr names this end.
func (*pipe) LocalAddr() net.Addr { return address{} }

// RemoteAddr names the other end.
func (*pipe) RemoteAddr() net.Addr { return address{} }

// SetDeadline always fails.
func (*pipe) SetDeadline(time.Time) error { return errNoDeadline }

// SetReadDeadline always fails.
func (*pipe) SetReadDeadline(time.Time) error { return errNoDeadline }

// SetWriteDeadline always fails.
func (*pipe) SetWriteDeadline(time.Time) error { return errNoDeadline }

type address struct{}

// Network is part of net.Addr.
func (address) Network() string { return schemeSSH }

// String is part of net.Addr.
func (address) String() string { return schemeSSH }

// head keeps the first bytes that are written to it.
type head struct {
	lock sync.Mutex
	text []byte
}

// Write never fails.
func (h *head) Write(text []byte) (int, error) {
	h.lock.Lock()
	defer h.lock.Unlock()

	h.text = append(h.text, text[:min(len(text), messageLimit-len(h.text))]...)

	return len(text), nil
}

func (h *head) line() string {
	h.lock.Lock()
	defer h.lock.Unlock()

	text := plain.Lines(string(h.text))
	if text == "" {
		return "ended without a message"
	}

	return strings.TrimPrefix(text, "ssh: ")
}
