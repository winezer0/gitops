package gitops

import (
	"net/http"
	"net/url"

	sharedproxy "github.com/winezer0/processkit/proxy"
)

func normalizeProxyPolicy(policy sharedproxy.Policy) (sharedproxy.Policy, error) {
	normalized, err := sharedproxy.Normalize(policy)
	if err != nil || normalized.Mode == sharedproxy.ModeInherit {
		return sharedproxy.Policy{}, ErrProxy
	}
	return normalized, nil
}

func proxyURLForPolicy(policy sharedproxy.Policy, request *http.Request) (*url.URL, error) {
	if request == nil || request.URL == nil {
		return nil, ErrProxy
	}
	normalized, err := normalizeProxyPolicy(policy)
	if err != nil {
		return nil, ErrProxy
	}
	switch normalized.Mode {
	case sharedproxy.ModeSystem:
		proxyURL, err := http.ProxyFromEnvironment(request)
		if err != nil {
			return nil, ErrProxy
		}
		return proxyURL, nil
	case sharedproxy.ModeDirect:
		return nil, nil
	case sharedproxy.ModeCustom:
		proxyURL, err := url.Parse(normalized.URL)
		if err != nil || proxyURL.Hostname() == "" {
			return nil, ErrProxy
		}
		return proxyURL, nil
	default:
		return nil, ErrProxy
	}
}
