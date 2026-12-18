package gitops

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	sharedproxy "github.com/winezer0/processkit/proxy"
)

const proxyEnvironmentHelper = "GITOPS_PROXY_ENVIRONMENT_HELPER"

func directProxyPolicy() sharedproxy.Policy {
	return sharedproxy.Policy{Mode: sharedproxy.ModeDirect}
}

func TestNormalizeProxyPolicy(t *testing.T) {
	tests := []struct {
		name    string
		policy  sharedproxy.Policy
		want    sharedproxy.Policy
		wantErr bool
	}{
		{name: "system drops unused URL", policy: sharedproxy.Policy{Mode: sharedproxy.ModeSystem, URL: "https://stale.example:8443"}, want: sharedproxy.Policy{Mode: sharedproxy.ModeSystem}},
		{name: "direct drops unused URL", policy: sharedproxy.Policy{Mode: sharedproxy.ModeDirect, URL: "https://stale.example:8443"}, want: directProxyPolicy()},
		{name: "custom normalizes SOCKS share URL", policy: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "socks://dXNlcjpwYXNz@proxy.example:1080#work"}, want: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "socks5://user:pass@proxy.example:1080"}},
		{name: "inherit must be resolved by caller", policy: sharedproxy.Policy{Mode: sharedproxy.ModeInherit}, wantErr: true},
		{name: "unknown mode rejected", policy: sharedproxy.Policy{Mode: "invalid"}, wantErr: true},
		{name: "custom URL required", policy: sharedproxy.Policy{Mode: sharedproxy.ModeCustom}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeProxyPolicy(test.policy)
			if (err != nil) != test.wantErr {
				t.Fatalf("normalizeProxyPolicy() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("normalizeProxyPolicy() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestProxyURLForPolicyDirectAndCustom(t *testing.T) {
	request, err := http.NewRequest(http.MethodGet, "https://git.example.test/repo.git", nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		policy  sharedproxy.Policy
		want    string
		wantErr bool
	}{
		{name: "direct bypasses proxy", policy: directProxyPolicy()},
		{name: "custom HTTP proxy", policy: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "http://proxy.example.test:8080"}, want: "http://proxy.example.test:8080"},
		{name: "custom SOCKS proxy", policy: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "socks5://proxy.example.test:1080"}, want: "socks5://proxy.example.test:1080"},
		{name: "SOCKS5H rejected", policy: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "socks5h://proxy.example.test:1080"}, wantErr: true},
		{name: "invalid mode", policy: sharedproxy.Policy{Mode: "invalid"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := proxyURLForPolicy(test.policy, request)
			if (err != nil) != test.wantErr {
				t.Fatalf("proxyURLForPolicy() error = %v, wantErr %t", err, test.wantErr)
			}
			if test.wantErr {
				return
			}
			if test.want == "" && got != nil {
				t.Fatalf("proxyURLForPolicy() = %v, want direct", got)
			}
			if test.want != "" && (got == nil || got.String() != test.want) {
				t.Fatalf("proxyURLForPolicy() = %v, want %q", got, test.want)
			}
		})
	}
}

func TestClientProxyResolvesPolicy(t *testing.T) {
	tests := []struct {
		name      string
		transport string
		callback  func(context.Context) (sharedproxy.Policy, error)
		want      sharedproxy.Policy
		wantErr   bool
	}{
		{name: "missing callback defaults to system", transport: TransportHTTPS, want: sharedproxy.Policy{Mode: sharedproxy.ModeSystem}},
		{name: "ssh bypasses proxy policy", transport: TransportSSH, want: directProxyPolicy()},
		{name: "custom callback", transport: TransportHTTPS, callback: func(context.Context) (sharedproxy.Policy, error) {
			return sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "http://proxy.example.test:8080"}, nil
		}, want: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "http://proxy.example.test:8080"}},
		{name: "inherit rejected", transport: TransportHTTPS, callback: func(context.Context) (sharedproxy.Policy, error) {
			return sharedproxy.Policy{Mode: sharedproxy.ModeInherit}, nil
		}, wantErr: true},
		{name: "callback error", transport: TransportHTTPS, callback: func(context.Context) (sharedproxy.Policy, error) { return sharedproxy.Policy{}, os.ErrInvalid }, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &Client{config: Config{ProxyFor: test.callback}}
			got, err := client.proxy(context.Background(), test.transport)
			if (err != nil) != test.wantErr {
				t.Fatalf("client.proxy() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("client.proxy() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestGitHTTPProxyUsesRequestPolicy(t *testing.T) {
	request, err := http.NewRequest(http.MethodGet, "https://git.example.test/repo.git", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		policy sharedproxy.Policy
		want   string
	}{
		{name: "direct", policy: directProxyPolicy()},
		{name: "custom", policy: sharedproxy.Policy{Mode: sharedproxy.ModeCustom, URL: "http://proxy.example.test:8080"}, want: "http://proxy.example.test:8080"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := withGitHTTPRedirectPolicy(request.Context(), Config{}, TransportHTTPS, test.policy)
			got, err := gitHTTPProxy(request.WithContext(ctx))
			if err != nil {
				t.Fatal(err)
			}
			if test.want == "" && got != nil {
				t.Fatalf("gitHTTPProxy() = %v, want direct", got)
			}
			if test.want != "" && (got == nil || got.String() != test.want) {
				t.Fatalf("gitHTTPProxy() = %v, want %q", got, test.want)
			}
		})
	}
}

func TestProxySystemPolicyUsesEnvironment(t *testing.T) {
	for _, test := range []struct {
		name      string
		noProxy   string
		wantProxy string
	}{
		{name: "uses HTTPS_PROXY", wantProxy: "http://127.0.0.1:9050"},
		{name: "respects NO_PROXY", noProxy: "git.example.test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.Command(os.Args[0], "-test.run=^TestProxyEnvironmentHelper$")
			command.Env = proxyHelperEnvironment(test.noProxy, test.wantProxy)
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("system proxy helper failed: %v\n%s", err, output)
			}
		})
	}
}

func TestProxyEnvironmentHelper(t *testing.T) {
	if os.Getenv(proxyEnvironmentHelper) != "1" {
		return
	}
	request, err := http.NewRequest(http.MethodGet, "https://git.example.test/repo.git", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := proxyURLForPolicy(sharedproxy.Policy{Mode: sharedproxy.ModeSystem}, request)
	if err != nil {
		t.Fatal(err)
	}
	want := os.Getenv("GITOPS_PROXY_EXPECTED")
	if want == "" {
		if got != nil {
			t.Fatalf("system proxy = %v, want direct due to NO_PROXY", got)
		}
		return
	}
	wantURL, err := url.Parse(want)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.String() != wantURL.String() {
		t.Fatalf("system proxy = %v, want %q", got, want)
	}
}

func proxyHelperEnvironment(noProxy, expected string) []string {
	proxyNames := map[string]bool{
		"http_proxy": true, "https_proxy": true, "all_proxy": true, "ftp_proxy": true, "no_proxy": true,
	}
	environment := make([]string, 0, len(os.Environ())+9)
	for _, entry := range os.Environ() {
		name, _, found := strings.Cut(entry, "=")
		if !found || !proxyNames[strings.ToLower(name)] {
			environment = append(environment, entry)
		}
	}
	environment = append(environment,
		proxyEnvironmentHelper+"=1",
		"HTTPS_PROXY=http://127.0.0.1:9050",
		"HTTP_PROXY=",
		"ALL_PROXY=",
		"NO_PROXY="+noProxy,
		"GITOPS_PROXY_EXPECTED="+expected,
	)
	return environment
}
