package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

const (
	defaultMetadataURL = "https://speed.cloudflare.com/meta"
	maxMetadataBytes   = 1 << 20
)

type metadataResponse struct {
	Hostname       string `json:"hostname"`
	HTTPProtocol   string `json:"httpProtocol"`
	ASN            int64  `json:"asn"`
	ASOrganization string `json:"asOrganization"`
	Country        string `json:"country"`
	Colo           struct {
		IATA string `json:"iata"`
	} `json:"colo"`
}

func fetchMetadata(ctx context.Context, cfg Config, client *http.Client) (*Metadata, error) {
	endpoint := cfg.MetadataURL
	if endpoint == "" {
		endpoint = defaultMetadataURL
	}
	requestContext, cancel := context.WithTimeout(ctx, cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestContext, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("construct metadata request")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("web-only metadata request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		return nil, fmt.Errorf("web-only metadata returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		if contextErr := requestContext.Err(); contextErr != nil {
			err = contextErr
		}
		return nil, fmt.Errorf("read web-only metadata: %w", err)
	}
	if len(body) > maxMetadataBytes {
		return nil, errors.New("web-only metadata exceeds 1 MiB")
	}
	var decoded metadataResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("decode web-only metadata: %w", err)
	}
	return &Metadata{
		Source:         "web_only_untrusted_observation",
		Hostname:       decoded.Hostname,
		HTTPProtocol:   decoded.HTTPProtocol,
		ASN:            decoded.ASN,
		ASOrganization: decoded.ASOrganization,
		Country:        decoded.Country,
		ColoIATA:       decoded.Colo.IATA,
		Redacted:       true,
	}, nil
}
