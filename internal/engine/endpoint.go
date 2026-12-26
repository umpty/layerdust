// Package engine talks to a Docker daemon over its HTTP interface.
package engine

import (
	"cmp"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultAddress = "unix:///var/run/docker.sock"
	defaultContext = "default"
	schemeUnix     = "unix"
	schemeTCP      = "tcp"
	schemePlain    = "http"
	schemeSecure   = "https"
	schemeSSH      = "ssh"
)

var (
	errAddress    = errors.New("not an address of a daemon, use unix://, tcp:// or ssh://")
	errBoth       = errors.New("give a host or a context, not both")
	errContext    = errors.New("no such context")
	errUnverified = errors.New("asks to skip the check of the certificate, which is not supported")
	errAuthority  = errors.New("holds no certificate")
)

// Settings say which daemon is meant, in the order in which the docker command looks at them.
type Settings struct {
	// Host is an address given as an option.
	Host string
	// Context is the name of a context given as an option.
	Context string
	// Home is the home directory of the user.
	Home string
	// Variable returns an environment variable, or nothing.
	Variable func(name string) string
}

// Endpoint is where a daemon listens.
type Endpoint struct {
	// Address is the location. A password is never in it, and a user name only with ssh.
	Address string

	location *url.URL
	secure   *tls.Config
}

// Far tells whether the daemon is reached over a network, where reading a lot takes long.
func (e Endpoint) Far() bool { return e.location.Scheme != schemeUnix }

type contextFile struct {
	Endpoints map[string]contextEndpoint `json:"Endpoints"`
}

type contextEndpoint struct {
	Host          string `json:"Host"`
	SkipTLSVerify bool   `json:"SkipTLSVerify"`
}

// Resolve finds the daemon that the docker command would use with the same settings.
func (s Settings) Resolve() (Endpoint, error) {
	host := s.Host
	name := s.Context

	switch {
	case host != "" && name != "":
		return Endpoint{}, errBoth
	case host == "" && name == "":
		host = s.Variable("DOCKER_HOST")
	case name == defaultContext:
		return s.fromHost(cmp.Or(s.Variable("DOCKER_HOST"), defaultAddress))
	}

	if host != "" {
		return s.fromHost(host)
	}

	return s.chosen(cmp.Or(name, s.Variable("DOCKER_CONTEXT")))
}

// chosen finds a context by its name, or the one that docker context use chose.
func (s Settings) chosen(name string) (Endpoint, error) {
	if name == "" {
		current, err := s.currentContext()
		if err != nil {
			return Endpoint{}, err
		}

		name = current
	}

	if name == "" || name == defaultContext {
		return s.fromHost(defaultAddress)
	}

	return s.fromContext(name)
}

func (s Settings) directory() string {
	if directory := s.Variable("DOCKER_CONFIG"); directory != "" {
		return directory
	}

	return filepath.Join(s.Home, ".docker")
}

func (s Settings) currentContext() (string, error) {
	path := filepath.Join(s.directory(), "config.json")

	//nolint:gosec // the path is that of the settings of the user
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the docker settings: %w", err)
	}

	var settings struct {
		CurrentContext string `json:"currentContext"`
	}

	if err := json.Unmarshal(content, &settings); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}

	return settings.CurrentContext, nil
}

func (s Settings) fromHost(host string) (Endpoint, error) {
	secure := (*tls.Config)(nil)

	if s.Variable("DOCKER_TLS_VERIFY") != "" {
		directory := s.Variable("DOCKER_CERT_PATH")
		if directory == "" {
			directory = s.directory()
		}

		loaded, err := certificates(directory)
		if err != nil {
			return Endpoint{}, err
		}

		secure = loaded
	} else if s.Variable("DOCKER_TLS") != "" {
		return Endpoint{}, fmt.Errorf("DOCKER_TLS without DOCKER_TLS_VERIFY %w", errUnverified)
	}

	return parse(host, secure)
}

func (s Settings) fromContext(name string) (Endpoint, error) {
	sum := sha256.Sum256([]byte(name))
	folder := hex.EncodeToString(sum[:])
	path := filepath.Join(s.directory(), "contexts", "meta", folder, "meta.json")

	//nolint:gosec // the name is hashed, so it cannot leave the directory
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Endpoint{}, fmt.Errorf("%w: %q", errContext, name)
	}

	if err != nil {
		return Endpoint{}, fmt.Errorf("read the context %q: %w", name, err)
	}

	var context contextFile
	if err := json.Unmarshal(content, &context); err != nil {
		return Endpoint{}, fmt.Errorf("read the context %q: %w", name, err)
	}

	endpoint := context.Endpoints["docker"]
	if endpoint.SkipTLSVerify {
		return Endpoint{}, fmt.Errorf("the context %q %w", name, errUnverified)
	}

	secure := (*tls.Config)(nil)

	material := filepath.Join(s.directory(), "contexts", "tls", folder, "docker")
	if _, err := os.Stat(material); err == nil {
		secure, err = certificates(material)
		if err != nil {
			return Endpoint{}, err
		}
	}

	return parse(endpoint.Host, secure)
}

func certificates(directory string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}

	authority := filepath.Join(directory, "ca.pem")

	//nolint:gosec // the directory comes from the settings of the user
	content, err := os.ReadFile(authority)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read the certificate authority: %w", err)
	}

	if err == nil {
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM(content) {
			return nil, fmt.Errorf("%s %w", authority, errAuthority)
		}
	}

	certificate, key := filepath.Join(directory, "cert.pem"), filepath.Join(directory, "key.pem")
	if _, err := os.Stat(certificate); err == nil {
		pair, err := tls.LoadX509KeyPair(certificate, key)
		if err != nil {
			return nil, fmt.Errorf("read the client certificate: %w", err)
		}

		config.Certificates = []tls.Certificate{pair}
	}

	return config, nil
}

// parse reads an address. The text of a wrong one is not repeated, because it can hold a password.
func parse(host string, secure *tls.Config) (Endpoint, error) {
	location, err := url.Parse(host)
	if err != nil {
		return Endpoint{}, errAddress
	}

	if !understood(location) {
		return Endpoint{}, errAddress
	}

	if location.Scheme == schemeSecure && secure == nil {
		secure = &tls.Config{MinVersion: tls.VersionTLS12}
	}

	if port := defaultPort(location.Scheme, secure != nil); port != "" && location.Port() == "" {
		location.Host += ":" + port
	}

	shown := location.Scheme + "://" + location.Host + location.Path
	if user := location.User.Username(); location.Scheme == schemeSSH && user != "" {
		shown = location.Scheme + "://" + url.User(user).String() + "@" + location.Host
	}

	return Endpoint{Address: shown, location: location, secure: secure}, nil
}

func understood(location *url.URL) bool {
	switch location.Scheme {
	case schemeUnix:
		return location.Host == "" && filepath.IsAbs(location.Path)
	case schemeTCP, schemePlain, schemeSecure:
		return location.Hostname() != ""
	case schemeSSH:
		_, password := location.User.Password()

		return location.Hostname() != "" && !strings.HasPrefix(location.Hostname(), "-") &&
			strings.Trim(location.Path, "/") == "" && !password
	default:
		return false
	}
}

func defaultPort(scheme string, secure bool) string {
	switch {
	case scheme == schemePlain:
		return "80"
	case scheme == schemeSecure:
		return "443"
	case scheme == schemeTCP && secure:
		return "2376"
	case scheme == schemeTCP:
		return "2375"
	default:
		return ""
	}
}
