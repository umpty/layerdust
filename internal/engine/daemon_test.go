package engine_test

import (
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/fake"
)

const (
	apiVersion = "ApiVersion"
	unreadable = "cannot be read"
)

func open(t *testing.T, settings engine.Settings) (*engine.Daemon, error) {
	t.Helper()

	if settings.Variable == nil {
		settings.Variable = func(string) string { return "" }
	}

	endpoint, err := settings.Resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	daemon, err := engine.Open(t.Context(), endpoint)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	return daemon, nil
}

func TestRefusesDaemonsItDoesNotKnow(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name    string
		version map[string]any
		want    string
	}{
		{"old", map[string]any{apiVersion: "1.40"}, "older than Docker 20.10"},
		{"far newer", map[string]any{apiVersion: "1.99", "MinAPIVersion": "1.90"}, "use a newer version"},
		{"podman", map[string]any{apiVersion: "1.41", "Components": []map[string]string{{"Name": "Podman Engine"}}}, "is Podman"},
		{"windows", map[string]any{apiVersion: "1.45", "Os": "windows"}, "Windows containers"},
		{"nonsense", map[string]any{apiVersion: "one"}, unreadable},
		{"negative", map[string]any{apiVersion: "1.-5"}, unreadable},
		{"nonsense below", map[string]any{apiVersion: "1.50", "MinAPIVersion": "2"}, unreadable},
		{"another type", map[string]any{apiVersion: 5}, "read the answer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			world := fake.New()
			world.Version = test.version

			if _, err := open(t, engine.Settings{Host: world.Start(t)}); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %s", err, test.want)
			}
		})
	}
}

func TestExplainsAnAnswerThatIsNoSuccess(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name   string
		answer http.HandlerFunc
		want   string
	}{
		{"with a message", func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusForbidden)
			_, _ = writer.Write([]byte(`{"message":"not for you"}`)) //nolint:errcheck // the test sees it
		}, "not for you"},
		{"without one", func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusBadGateway)
			_, _ = writer.Write([]byte(`<html>`)) //nolint:errcheck // the test sees it
		}, "502 Bad Gateway"},
		{"a redirect", func(writer http.ResponseWriter, request *http.Request) {
			http.Redirect(writer, request, "http://example.com", http.StatusFound)
		}, "redirect"},
		{"no JSON", func(writer http.ResponseWriter, _ *http.Request) {
			_, _ = writer.Write([]byte(`hello`)) //nolint:errcheck // the test sees it
		}, "read the answer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(test.answer)
			t.Cleanup(server.Close)

			_, err := open(t, engine.Settings{Host: server.URL})
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), server.URL) {
				t.Errorf("err = %v, want %s", err, test.want)
			}
		})
	}
}

func TestSaysWhereNobodyAnswers(t *testing.T) {
	t.Parallel()

	socket := filepath.Join(t.TempDir(), "none.sock")

	_, err := open(t, engine.Settings{Host: "unix://" + socket})
	if err == nil || !strings.Contains(err.Error(), "no answer from the daemon at unix://"+socket) {
		t.Errorf("err = %v", err)
	}
}

func TestTalksOverASocket(t *testing.T) {
	t.Parallel()

	// The path of a socket is limited to about a hundred bytes, and the directories of tests are longer.
	//nolint:usetesting // see above
	folder, err := os.MkdirTemp("/tmp", "layerdust")
	if err != nil {
		t.Fatalf("make a directory: %v", err)
	}

	t.Cleanup(func() {
		if removed := os.RemoveAll(folder); removed != nil {
			t.Errorf("clean up: %v", removed)
		}
	})

	var settings net.ListenConfig

	listener, err := settings.Listen(t.Context(), "unix", filepath.Join(folder, "s"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	server := httptest.NewUnstartedServer(fake.Shop())
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	daemon, err := open(t, engine.Settings{Host: "unix://" + filepath.Join(folder, "s")})
	if err != nil || daemon.Info.ServerVersion != "29.0.0" {
		t.Errorf("daemon = %+v, %v", daemon, err)
	}
}

func TestChecksTheCertificate(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(fake.Shop())
	t.Cleanup(server.Close)

	host := strings.Replace(server.URL, "https", "tcp", 1)
	right, wrong := t.TempDir(), t.TempDir()
	write(t, filepath.Join(right, "ca.pem"),
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))

	variables := func(directory string) func(string) string {
		return func(name string) string {
			return map[string]string{"DOCKER_TLS_VERIFY": "1", "DOCKER_CERT_PATH": directory}[name]
		}
	}

	if _, err := open(t, engine.Settings{Host: host, Variable: variables(right)}); err != nil {
		t.Errorf("with the right authority: %v", err)
	}

	if _, err := open(t, engine.Settings{Host: host, Variable: variables(wrong)}); err == nil ||
		!strings.Contains(err.Error(), "certificate") {
		t.Errorf("without an authority: %v", err)
	}

	write(t, filepath.Join(wrong, "ca.pem"), "nonsense")

	if _, err := (engine.Settings{Host: host, Variable: variables(wrong)}).Resolve(); err == nil ||
		!strings.Contains(err.Error(), "holds no certificate") {
		t.Errorf("with nonsense: %v", err)
	}

	write(t, filepath.Join(right, "cert.pem"), "nonsense")

	if _, err := (engine.Settings{Host: host, Variable: variables(right)}).Resolve(); err == nil ||
		!strings.Contains(err.Error(), "client certificate") {
		t.Errorf("with a broken client certificate: %v", err)
	}
}

func TestUsesTheCertificatesOfAContext(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(fake.Shop())
	t.Cleanup(server.Close)

	home := t.TempDir()
	path := meta(home, "secure")
	write(t, path, `{"Endpoints":{"docker":{"Host":"`+strings.Replace(server.URL, "https", "tcp", 1)+`"}}}`)
	write(t, strings.Replace(strings.Replace(path, "meta", "tls", 1), "meta.json", "docker/ca.pem", 1),
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))

	if _, err := open(t, engine.Settings{Context: "secure", Home: home}); err != nil {
		t.Errorf("open: %v", err)
	}
}

func TestReadsBothFormsOfUsage(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		text := `{"ApiVersion":"1.57","SystemTime":"2026-05-20T12:00:00Z"}`
		if strings.HasSuffix(request.URL.Path, "/system/df") {
			text = `{"ImageUsage":{"Items":[{"Id":"a"}]},"ContainerUsage":{"Items":[{"Id":"b"}]},` +
				`"VolumeUsage":{"Items":[{"Name":"c"}]},"BuildCacheUsage":{"Items":[{"ID":"d","Parent":"e"}]}}`
		}

		_, _ = writer.Write([]byte(text)) //nolint:errcheck // the test sees it
	}))
	t.Cleanup(server.Close)

	daemon, err := open(t, engine.Settings{Host: server.URL})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	usage, err := daemon.Usage(t.Context())
	if err != nil || len(usage.Images) != 1 || len(usage.Containers) != 1 || len(usage.Volumes) != 1 || len(usage.Cache) != 1 ||
		usage.Cache[0].Below()[0] != "e" {
		t.Errorf("usage = %+v, %v", usage, err)
	}
}
