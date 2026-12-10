package runtime

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

func TestDeployDrainRequiresExplicitCountersForEveryBackend(t *testing.T) {
	for _, tc := range []struct {
		name, body     string
		idle, observed bool
	}{
		{"idle", `[{"address":"127.0.0.1:3001","num_requests":0},{"address":"127.0.0.1:3002","num_requests":0}]`, true, true},
		{"busy", `[{"address":"127.0.0.1:3001","num_requests":1},{"address":"127.0.0.1:3002","num_requests":0}]`, false, true},
		{"missing backend", `[{"address":"127.0.0.1:3001","num_requests":0}]`, false, false},
		{"missing counter", `[{"address":"127.0.0.1:3001","num_requests":0},{"address":"127.0.0.1:3002"}]`, false, false},
		{"duplicate backend", `[{"address":"127.0.0.1:3001","num_requests":0},{"address":"127.0.0.1:3002","num_requests":0},{"address":"127.0.0.1:3002","num_requests":1}]`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Caddy{client: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/reverse_proxy/upstreams" {
					t.Fatal(r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}}
			if idle, seen := c.upstreamsIdle(context.Background(), map[string]int{"127.0.0.1:3001": 1, "127.0.0.1:3002": 1}); idle != tc.idle || seen != tc.observed {
				t.Fatal(idle, seen)
			}
		})
	}
}

func TestDeployDrainRejectsDirectIngress(t *testing.T) {
	const private = `{"3000/tcp":[{"HostIP":"127.0.0.1","HostPort":"3001"}]}`
	for _, tc := range []struct {
		name, ports, network string
		want                 bool
	}{
		{"managed binding", private, "stack_default", true},
		{"public binding", strings.Replace(private, "127.0.0.1", "0.0.0.0", 1), "stack_default", false},
		{"untracked loopback", strings.Replace(private, "3001", "3002", 1), "stack_default", false},
		{"shared network", private, "external", false},
		{"missing binding", `{}`, "stack_default", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var container Container
			data := fmt.Sprintf(`{"State":{"Running":true},"HostConfig":{"NetworkMode":%q},"NetworkSettings":{"Networks":{%q:{}},"Ports":%s}}`, tc.network, tc.network, tc.ports)
			if err := json.Unmarshal([]byte(data), &container); err != nil {
				t.Fatal(err)
			}
			if coveredDeployIngress([]Container{container}, "stack_", map[string]int{"127.0.0.1:3001": 1}) != tc.want {
				t.Fatal("unexpected ingress coverage")
			}
		})
	}
}

func TestDeployDrainRejectsAlternateCaddyRoutes(t *testing.T) {
	backends := map[string]int{"127.0.0.1:3001": 1}
	for _, tc := range []struct {
		other string
		want  bool
	}{
		{`,{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:3002"}]}`, true},
		{`,{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:3001"}]}`, false},
		{`,{"handler":"reverse_proxy","upstreams":[{"dial":"localhost:3001"}]}`, false},
		{`,{"handler":"reverse_proxy","dynamic_upstreams":{"source":"a"}}`, false},
	} {
		var live any
		if err := json.Unmarshal([]byte(`[{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:3001"}]}`+tc.other+`]`), &live); err != nil {
			t.Fatal(err)
		}
		if onlyTrackedBackends(live, backends) != tc.want {
			t.Fatal("incorrect proxy coverage", tc.other)
		}
	}
}

func TestFullStackDrainWithRealCaddy(t *testing.T) {
	binary := os.Getenv("DOCKYARD_TEST_CADDY_BINARY")
	if binary == "" {
		t.Skip("requires a disposable real Caddy server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "dy-drain-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	started, release := make(chan struct{}), make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer app.Close()
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	path, socket := filepath.Join(dir, "Caddyfile"), filepath.Join(dir, "admin")
	p := model.Project{ID: "demo", Domains: []string{"127.0.0.1"}, BluePort: app.Listener.Addr().(*net.TCPAddr).Port, Active: "blue", State: "running"}
	caddyfile := fmt.Sprintf("{\n admin unix/%s\n https_port %d\n default_bind 127.0.0.1\n auto_https disable_redirects\n local_certs\n skip_install_trust\n}\nimport %s/*.caddy\n", socket, port, dir)
	if err := os.WriteFile(path, []byte(caddyfile), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, p.ID+".caddy"), Snippet(p, p.Active), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "run", "--config", path, "--adapter", "caddyfile")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	c := Caddy{Config: config.Config{CaddySites: dir, Caddyfile: path, CaddyBinary: binary, CaddyAdminSocket: socket}, Runner: localDockerRunner{}}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // Disposable loopback server with its own CA.
	defer client.CloseIdleConnections()
	get := func(path string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://127.0.0.1:%d%s", port, path), nil)
		if err != nil {
			return 0, err
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		_, err = io.Copy(io.Discard, res.Body)
		return res.StatusCode, err
	}
	for {
		status, err := get("/")
		if err == nil && status == http.StatusNoContent {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("Caddy did not start", status, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	response := make(chan int, 1)
	go func() { status, _ := get("/slow"); response <- status }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("slow request did not reach Caddy's upstream")
	}
	probe, err := c.SetDeployMaintenance(ctx, p, p)
	if err != nil || probe == nil {
		t.Fatal("no drain probe after switching to maintenance", err)
	}
	if idle, known := probe(ctx); idle || !known {
		t.Fatal("active request lost from counters", idle, known)
	}
	if status, err := get("/"); err != nil || status != http.StatusServiceUnavailable {
		t.Fatal("maintenance still routed new requests", status, err)
	}
	close(release)
	if status := <-response; status != http.StatusNoContent {
		t.Fatal("in-flight request did not complete", status)
	}
	for {
		idle, known := probe(ctx)
		if !known {
			t.Fatal("idle backend disappeared from counters")
		}
		if idle {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("Caddy did not report that the backend went idle")
		case <-time.After(50 * time.Millisecond):
		}
	}
	p.State = "stopped"
	if err := c.Ensure(ctx, p); err != nil {
		t.Fatal("tracked maintenance failed re-verification", err)
	}
	if slot, err := c.Observe(ctx, p); slot != "" || err != nil {
		t.Fatal("tracked maintenance failed recovery observation", slot, err)
	}
}
