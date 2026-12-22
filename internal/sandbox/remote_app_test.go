package sandbox

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

func TestControllerCleanupRequiresOwnershipAndConfirmedRemoval(t *testing.T) {
	identity := RemoteApp{Owner: strings.Repeat("1", 32), Account: strings.Repeat("a", 64), Root: t.TempDir(), Profile: "work"}
	id := strings.Repeat("c", 64)
	for _, mode := range []string{"owned", "missing", "proxy", "worker", "name", "owner", "mount", "node", "transport", "nested-404", "lost-response"} {
		t.Run(mode, func(t *testing.T) {
			app := identity
			var deletes, inspects atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.51")
				w.Header().Set("Content-Type", "application/json")
				if r.Method == "DELETE" {
					if path != "/containers/"+id || r.URL.Query().Get("force") != "1" {
						t.Error("deletion must target the immutable ID")
					}
					deletes.Add(1)
					switch mode {
					case "nested-404":
						w.WriteHeader(http.StatusNotFound)
					case "lost-response":
						w.WriteHeader(http.StatusInternalServerError)
					default:
						w.WriteHeader(http.StatusNoContent)
					}
					return
				}
				inspects.Add(1)
				if path != "/containers/"+app.name()+"/json" && path != "/containers/"+id+"/json" {
					t.Error("inspected unexpected identity")
				}
				if mode == "missing" || mode == "lost-response" && deletes.Load() > 0 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if mode == "transport" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				host := &container.HostConfig{Runtime: "runc", NetworkMode: "none", Mounts: []mount.Mount{
					{Type: mount.TypeBind, Source: app.IPC(), Target: workerpolicy.RemoteIPC, ReadOnly: true},
					{Type: mount.TypeBind, Source: filepath.Join(app.Home(), ".codex"), Target: workerpolicy.RemoteHome + "/.codex"},
				}}
				v := container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: id, Name: "/" + app.name(), HostConfig: host}, Config: &container.Config{User: fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid()), Labels: map[string]string{workerpolicy.RemoteLabel: app.Owner}}}
				switch mode {
				case "proxy":
					v.Config.Labels["io.codex-dock.proxy-layout"] = "auth"
				case "worker":
					v.Config.Labels[labelManaged] = "true"
				case "name":
					v.Name += "-other"
				case "owner":
					v.Config.Labels[workerpolicy.RemoteLabel] = "unknown"
				case "mount":
					host.Mounts[0].Source = app.Root
				}
				_ = json.NewEncoder(w).Encode(v)
			}))
			defer srv.Close()
			c, err := client.NewClientWithOpts(client.WithHost(srv.URL), client.WithVersion("1.51"), client.WithHTTPClient(srv.Client()))
			if err != nil {
				t.Fatal(err)
			}
			m := &Manager{cli: c}
			defer m.Close()
			app.Endpoint = m.RemoteEndpoint()
			if mode == "node" {
				app.Endpoint += "-other"
			}
			err = m.StopRemoteApp(t.Context(), app)
			success := mode == "owned" || mode == "missing" || mode == "lost-response"
			deleteOK := mode == "owned" || mode == "nested-404" || mode == "lost-response"
			if (err == nil) != success || (deletes.Load() == 1) != deleteOK || deletes.Load() > 1 || (inspects.Load() == 0) != (mode == "node") {
				t.Fatalf("unexpected cleanup (%v, inspected %d, removed %d)", err, inspects.Load(), deletes.Load())
			}
		})
	}
}

func TestRemoteAppRejectsUnsafeIdentity(t *testing.T) {
	app := RemoteApp{Owner: strings.Repeat("0", 32), Account: strings.Repeat("a", 64), Port: 18084}
	digest := "sha256:" + strings.Repeat("2", 64)
	for _, bad := range []string{"", "sha256:", "sha256:" + strings.Repeat("z", 64)} {
		if _, _, err := app.config("/guard", bad); err == nil {
			t.Fatal("invalid digest accepted")
		}
	}
	if _, _, err := app.config("relative", digest); err == nil {
		t.Fatal("untrusted bootstrap")
	}
	app.Owner = "../" + app.Owner[3:]
	if app.ValidIdentity() {
		t.Fatal("unsafe path component")
	}
}
