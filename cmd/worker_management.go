package cmd

import (
	"os"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/kataguard"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/spf13/viper"
)

type proxyClientSettings struct {
	adminURL, containerURL, secret, file string
}

func configuredProxyClient() proxyClientSettings {
	c := proxyClientSettings{
		adminURL: viper.GetString("proxy.admin_url"), containerURL: viper.GetString("proxy.container_url"),
		secret: viper.GetString("proxy.admin_secret"), file: viper.GetString("proxy.admin_secret_file"),
	}
	if c.adminURL == "" {
		c.adminURL = "http://127.0.0.1:18081"
	}
	if c.containerURL == "" {
		c.containerURL = "http://codex-auth-proxy:18080"
	}
	if value, ok := os.LookupEnv("CODEX_DOCK_PROXY_ADMIN_SECRET"); ok {
		c.secret = value
	}
	return c
}

// Management reconnects only when needed. Keep the admin secret in the host
// configuration; worker labels contain connection URLs, never that secret.
func managementConfig() sandbox.ManagerConfig {
	return sandbox.ManagerConfig{Verbose: verbose, KataConfig: &kataguard.Config{Socket: viper.GetString("kata.node_socket")}, ProxyConnector: func(adminURL, containerURL string) (authproxy.Service, error) {
		c := configuredProxyClient()
		if adminURL == "" {
			adminURL = c.adminURL
		}
		if containerURL == "" {
			containerURL = c.containerURL
		}
		secret, err := automaticProxyAdminSecret(adminURL, c.secret, c.file)
		if err != nil {
			return nil, err
		}
		return authproxy.NewRemoteProxy(adminURL, containerURL, secret)
	}}
}
