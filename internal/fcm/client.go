package fcm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"twitcasting-fcm-receiver/internal/client"
)

type FCMClient struct {
	Client               *client.Client
	installationsBaseURL string
	registrationsBaseURL string
	siteBaseURL          string
	webBaseURL           string
}

const (
	defaultInstallationsBaseURL = "https://firebaseinstallations.googleapis.com/v1"
	defaultRegistrationsBaseURL = "https://fcmregistrations.googleapis.com/v1"
	defaultSiteBaseURL          = "https://frontendapi.twitcasting.tv"
)

func NewFCMClient() FCMClient {
	return FCMClient{
		Client:               client.NewClient(),
		installationsBaseURL: defaultInstallationsBaseURL,
		registrationsBaseURL: defaultRegistrationsBaseURL,
		siteBaseURL:          defaultSiteBaseURL,
	}
}

func (fc FCMClient) doJSON(ctx context.Context, url string, hdr http.Header, in, out any) error {
	return fc.doJSONMethod(ctx, http.MethodPost, url, hdr, in, out)
}

type HTTPError struct {
	Status      int
	Method, URL string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s %s: %d", e.Method, e.URL, e.Status) }

func (fc FCMClient) doJSONMethod(ctx context.Context, method, url string, hdr http.Header, in, out any) error {
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}

	hdr.Set("Content-Type", "application/json")
	hdr.Set("Accept", "application/json")

	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header = hdr.Clone()
	resp, err := fc.Client.HTTPClient.Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return err
	}
	if len(body) > 1<<20 {
		return fmt.Errorf("response exceeds 1 MiB")
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Status: resp.StatusCode, Method: method, URL: req.URL.Host}
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}
