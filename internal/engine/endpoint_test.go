package engine_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/layerdust/internal/engine"
)

const (
	standard        = "unix:///var/run/docker.sock"
	hostVariable    = "DOCKER_HOST"
	contextVariable = "DOCKER_CONTEXT"
	configVariable  = "DOCKER_CONFIG"
	defaultName     = "default"
	noAddress       = "not an address"
	far             = "far"
	plainHost       = "tcp://a:1"
	otherHost       = "tcp://b:1"
)

func write(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("make a directory: %v", err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write a file: %v", err)
	}
}

func meta(home, name string) string {
	sum := sha256.Sum256([]byte(name))

	return filepath.Join(home, ".docker", "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json")
}

func TestFindsTheDaemonThatDockerWouldUse(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	write(t, meta(home, far), `{"Name":"far","Endpoints":{"docker":{"Host":"ssh://me@far.example"}}}`)
	write(t, meta(home, "near"), `{"Name":"near","Endpoints":{"docker":{"Host":"unix:///run/near.sock"}}}`)

	chosen := filepath.Join(t.TempDir(), "settings")
	write(t, filepath.Join(chosen, "config.json"), `{"currentContext":"near"}`)

	if err := os.CopyFS(filepath.Join(chosen, "contexts"), os.DirFS(filepath.Join(home, ".docker", "contexts"))); err != nil {
		t.Fatalf("copy the contexts: %v", err)
	}

	for _, test := range []struct {
		name          string
		host, context string
		variables     map[string]string
		want          string
	}{
		{"nothing is set", "", "", nil, standard},
		{"an option", plainHost, "", map[string]string{hostVariable: otherHost}, plainHost},
		{"a context as an option", "", far, map[string]string{hostVariable: otherHost}, "ssh://me@far.example"},
		{"the host from outside", "", "", map[string]string{hostVariable: "tcp://b", contextVariable: far}, "tcp://b:2375"},
		{"the context from outside", "", "", map[string]string{contextVariable: far, configVariable: chosen}, "ssh://me@far.example"},
		{"the context that was chosen", "", "", map[string]string{configVariable: chosen}, "unix:///run/near.sock"},
		{"the default context", "", defaultName, map[string]string{configVariable: chosen}, standard},
		{"the default context with a host", "", defaultName, map[string]string{hostVariable: otherHost}, otherHost},
		{"the default context from outside", "", "", map[string]string{contextVariable: defaultName}, standard},
		{"a password in a host", "tcp://me:hunter2@a:1", "", nil, plainHost},
		{"a secure host", "https://a", "", nil, "https://a:443"},
		{"a plain host", "http://a/below", "", nil, "http://a:80/below"},
		{"a host with ssh", "ssh://me@a:22", "", nil, "ssh://me@a:22"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			endpoint, err := engine.Settings{
				Host: test.host, Context: test.context, Home: home, Variable: func(name string) string { return test.variables[name] },
			}.Resolve()
			if err != nil || endpoint.Address != test.want {
				t.Errorf("address = %q, %v, want %q", endpoint.Address, err, test.want)
			}
		})
	}
}

func TestRefusesWrongAddresses(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	write(t, meta(home, "lax"), `{"Endpoints":{"docker":{"Host":"tcp://a:1","SkipTLSVerify":true}}}`)
	write(t, meta(home, "broken"), `{"Endpoints":`)
	write(t, meta(home, "empty"), `{}`)

	broken := t.TempDir()
	write(t, filepath.Join(broken, "config.json"), `{`)

	for _, test := range []struct {
		name          string
		host, context string
		variables     map[string]string
		want          string
	}{
		{"an unknown scheme", "npipe:////./pipe/docker", "", nil, noAddress},
		{"no scheme", "localhost:2375", "", nil, noAddress},
		{"a relative socket", "unix://run/docker.sock", "", nil, noAddress},
		{"no host", "tcp://", "", nil, noAddress},
		{"an option for ssh", "ssh://-oProxyCommand=true", "", nil, noAddress},
		{"a password for ssh", "ssh://me:hunter2@a", "", nil, noAddress},
		{"a path for ssh", "ssh://a/run/docker.sock", "", nil, noAddress},
		{"no address at all", "tcp://hunter2\x7f", "", nil, noAddress},
		{"both", "tcp://a", "b", nil, "not both"},
		{"an unknown context", "", "none", nil, `no such context: "none"`},
		{"a path as a context", "", "../../x", nil, "no such context"},
		{"a context without a check", "", "lax", nil, "skip the check of the certificate"},
		{"a broken context", "", "broken", nil, `read the context "broken"`},
		{"a context without docker", "", "empty", nil, noAddress},
		{"broken settings", "", "", map[string]string{configVariable: broken}, "config.json"},
		{"no check from outside", "tcp://a", "", map[string]string{"DOCKER_TLS": "1"}, "skip the check of the certificate"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := engine.Settings{
				Host: test.host, Context: test.context, Home: home, Variable: func(name string) string { return test.variables[name] },
			}.Resolve()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %s", err, test.want)
			}

			if err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the password shows: %v", err)
			}
		})
	}
}
