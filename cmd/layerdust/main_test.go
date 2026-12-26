package main_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

const hostOption = "--host"

// One program at a time: they all write their coverage to the same file, and two at once get in each other's way.
//
//nolint:gochecknoglobals // it guards a directory that all tests share
var coverage sync.Mutex

// session is the program next to a server that answers like an empty daemon.
type session struct {
	t       *testing.T
	binary  string
	address string
	path    string
	reached chan struct{}
	block   chan struct{}
}

func newSession(t *testing.T) *session {
	t.Helper()

	return newWaitingSession(t, nil)
}

// newWaitingSession has a server that only goes on when the channel is closed.
func newWaitingSession(t *testing.T, block chan struct{}) *session {
	t.Helper()

	session := &session{t: t, binary: build(t), path: os.Getenv("PATH"), reached: make(chan struct{}), block: block}
	server := httptest.NewServer(session)
	t.Cleanup(server.Close)

	session.address = "tcp://" + strings.TrimPrefix(server.URL, "http://")

	return session
}

// ServeHTTP answers with nothing in every list. It can wait first, so that the program can be stopped at that moment.
func (s *session) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	text := "[]"

	switch {
	case strings.HasSuffix(request.URL.Path, "/version"):
		text = `{"ApiVersion":"1.52"}`
	case strings.HasSuffix(request.URL.Path, "/info"):
		text = `{"ServerVersion":"29.0.0","Driver":"overlay2","SystemTime":"2026-05-20T12:00:00Z"}`
	case strings.HasSuffix(request.URL.Path, "/events"):
		text = ""
	case strings.HasSuffix(request.URL.Path, "/system/df"):
		if s.block != nil {
			close(s.reached)
			<-s.block
		}

		text = "{}"
	}

	//nolint:errcheck // the test sees what is missing
	_, _ = writer.Write([]byte(text))
}

func (s *session) run(arguments ...string) (stdout, stderr string, code int) {
	s.t.Helper()

	var out, faults strings.Builder

	command := exec.CommandContext(s.t.Context(), s.binary, arguments...)
	command.Env = []string{
		"DOCKER_HOST=" + s.address, "HOME=" + s.t.TempDir(), "PATH=" + s.path, "GOCOVERDIR=" + os.Getenv("GOCOVERDIR"),
	}
	command.Stdout, command.Stderr = &out, &faults
	code = exitCode(s.t, run(command))

	return out.String(), faults.String(), code
}

func (s *session) check(code int, stdout, stderr string, arguments ...string) {
	s.t.Helper()

	gotOut, gotErr, got := s.run(arguments...)
	if got != code {
		s.t.Errorf("%q: exit code %d, want %d\n%s%s", arguments, got, code, gotOut, gotErr)
	}

	expect(s.t, "stdout", gotOut, stdout)
	expect(s.t, "stderr", gotErr, stderr)
}

func TestFindsNothingOnAnEmptyDaemon(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check(0, "Nothing is certainly not needed.", "")
	session.check(0, "Nothing to remove.", "", "clean", "--yes")
	session.check(1, "", "layerdust: there is no image, container or volume x\n", "why", "x")
}

func TestAnswersWithoutADaemon(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.address = "tcp://127.0.0.1:1"

	session.check(0, "usage: layerdust", "", "--help")
	session.check(0, "usage: layerdust clean", "", "clean", "-h")
	session.check(0, "layerdust ", "", "--version")
	session.check(0, ".TH LAYERDUST 1", "", "man")
	session.check(0, "complete -F _layerdust", "", "completions", "bash")
	session.check(2, "", "layerdust: unknown option \"--unknown\"\nusage: layerdust [options] [command]\n", "--unknown")
	session.check(2, "", "usage: layerdust clean [options]\n", "clean", "--image")
	session.check(1, "", "layerdust: no answer from the daemon at tcp://127.0.0.1:1: ")
	session.check(2, "", "nobody can answer", "clean")
	session.check(1, "", "find the daemon: no such context", "--context", "none")
}

func TestFailsWhenOutputCannotBeWritten(t *testing.T) {
	t.Parallel()

	readOnly, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}

	t.Cleanup(func() { closeFile(t, readOnly) })

	for _, arguments := range [][]string{{"--help"}, {hostOption, newSession(t).address}} {
		var stderr strings.Builder

		command := exec.CommandContext(t.Context(), build(t), arguments...)
		command.Stdout = readOnly
		command.Stderr = &stderr

		if got := exitCode(t, run(command)); got != 1 {
			t.Errorf("%q: exit code = %d, want 1", arguments, got)
		}

		expect(t, "stderr", stderr.String(), "layerdust: ")
	}
}

func TestStopsQuietlyWhenOutputIsClosed(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	t.Cleanup(func() { closeFile(t, writer) })
	closeFile(t, reader)

	var stderr strings.Builder

	command := exec.CommandContext(t.Context(), build(t), "--help")
	command.Stdout = writer
	command.Stderr = &stderr

	if err := run(command); !killedBy(err, syscall.SIGPIPE) {
		t.Errorf("run: %v, want %v", err, syscall.SIGPIPE)
	}

	expect(t, "stderr", stderr.String(), "")
}

func TestStopsOnASignal(t *testing.T) {
	t.Parallel()

	for _, sent := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		session := newWaitingSession(t, make(chan struct{}))
		command := exec.CommandContext(t.Context(), session.binary, hostOption, session.address)
		command.Env = append(os.Environ(), "HOME="+t.TempDir())

		if got := exitCode(t, session.interrupt(command, sent)); got != 128+int(sent) {
			t.Errorf("exit code = %d, want %d", got, 128+int(sent))
		}
	}
}

// interrupt sends a signal while the program waits for the daemon.
func (s *session) interrupt(command *exec.Cmd, sent syscall.Signal) error {
	s.t.Helper()

	defer close(s.block)

	coverage.Lock()
	defer coverage.Unlock()

	if err := command.Start(); err != nil {
		s.t.Fatalf("start: %v", err)
	}

	<-s.reached

	if err := command.Process.Signal(sent); err != nil {
		s.t.Fatalf("send %v: %v", sent, err)
	}

	if err := command.Wait(); err != nil {
		return fmt.Errorf("%s: %w", command.Path, err)
	}

	return nil
}

// TestTalksThroughSSH puts a program in the place of ssh that connects to the daemon the way dial-stdio does.
func TestTalksThroughSSH(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	folder := t.TempDir()
	script := "#!/usr/bin/env bash\nexec 3<>/dev/tcp/" + strings.Replace(strings.TrimPrefix(session.address, "tcp://"), ":", "/", 1) +
		"\necho \"$@\" >> \"$0.log\"\ncat <&3 &\ncat >&3\n"
	replace(t, filepath.Join(folder, "ssh"), script)
	session.path = folder + ":" + session.path

	session.check(0, "ssh://me@box:2222", "", hostOption, "ssh://me@box:2222")

	//nolint:gosec // it is in a directory of this test
	arguments, err := os.ReadFile(filepath.Join(folder, "ssh.log"))
	if err != nil || !strings.Contains(string(arguments), "-T -o ConnectTimeout=15 -p 2222 -l me -- box docker system dial-stdio\n") {
		t.Errorf("ssh was called with %q, %v", arguments, err)
	}

	replace(t, filepath.Join(folder, "ssh"), "#!/usr/bin/env bash\necho 'Permission denied (publickey).' >&2\nexit 255\n")
	session.check(1, "", "no answer from the daemon at ssh://box: ssh: Permission denied (publickey).", hostOption, "ssh://box")
}

func replace(t *testing.T, path, content string) {
	t.Helper()

	//nolint:gosec // it is a program
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func run(command *exec.Cmd) error {
	coverage.Lock()
	defer coverage.Unlock()

	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", command.Path, err)
	}

	return nil
}

func expect(t *testing.T, stream, got, want string) {
	t.Helper()

	if want == "" && got != "" || !strings.Contains(got, want) {
		t.Errorf("%s = %q, want %q", stream, got, want)
	}
}

func exitCode(t *testing.T, err error) int {
	t.Helper()

	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}

	if err != nil {
		t.Fatalf("run: %v", err)
	}

	return 0
}

func killedBy(err error, signal syscall.Signal) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}

	status, ok := exit.Sys().(syscall.WaitStatus)

	return ok && status.Signaled() && status.Signal() == signal
}

func closeFile(t *testing.T, file *os.File) {
	t.Helper()

	if err := file.Close(); err != nil {
		t.Errorf("close %s: %v", file.Name(), err)
	}
}

func build(t *testing.T) string {
	t.Helper()

	binary := filepath.Join(t.TempDir(), "layerdust")
	arguments := []string{buildCommand, "-o", binary}
	if os.Getenv("GOCOVERDIR") != "" {
		arguments = append(arguments, "-cover", "-covermode=atomic")
	}

	if output, err := exec.CommandContext(t.Context(), "go", arguments...).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, output)
	}

	return binary
}
