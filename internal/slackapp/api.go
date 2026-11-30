package slackapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/slack-go/slack"
)

// API is the part of Slack's Web API the setup uses.
type API interface {
	// CreateApp creates an app from a manifest with an app configuration
	// token.
	CreateApp(ctx context.Context, configToken string, manifest json.RawMessage) (CreatedApp, error)
	// SetIcon sets an app's icon with an app configuration token.
	SetIcon(ctx context.Context, configToken, appID string, png []byte) error
	// ExchangeCode finishes an OAuth install and returns its bot token.
	ExchangeCode(ctx context.Context, clientID, clientSecret, code, redirectURI string) (Installation, error)
}

// CreatedApp is a new app's ID and credentials.
type CreatedApp struct {
	AppID         string
	ClientID      string
	ClientSecret  string
	SigningSecret string
}

// Installation is the result of an OAuth install.
type Installation struct {
	BotToken string
	TeamID   string
	TeamName string
	AppID    string
	// UserID is who installed the app.
	UserID string
}

// SlackAPI calls Slack's Web API.
type SlackAPI struct {
	client     *slack.Client
	httpClient *http.Client
	apiURL     string
}

var _ API = (*SlackAPI)(nil)

// NewSlackAPI creates a SlackAPI. apiURL overrides Slack's API URL, for
// tests; it ends with a slash.
func NewSlackAPI(httpClient *http.Client, apiURL string) *SlackAPI {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	opts := []slack.Option{slack.OptionHTTPClient(httpClient)}
	if apiURL != "" {
		opts = append(opts, slack.OptionAPIURL(apiURL))
	}
	return &SlackAPI{client: slack.New("", opts...), httpClient: httpClient, apiURL: apiURL}
}

// CreateApp creates an app from a manifest.
func (s *SlackAPI) CreateApp(ctx context.Context, configToken string, manifest json.RawMessage) (CreatedApp, error) {
	resp, err := s.client.CreateManifestRawContext(ctx, manifest, configToken)
	if err != nil {
		// slack explains a manifest it rejects
		var details []string
		if resp != nil {
			for _, e := range resp.Errors {
				details = append(details, e.Pointer+": "+e.Message)
			}
		}
		if len(details) > 0 {
			err = fmt.Errorf("%w (%s)", err, strings.Join(details, "; "))
		}
		return CreatedApp{}, fmt.Errorf("failed to create slack app: %w", err)
	}
	if resp.Credentials == nil {
		return CreatedApp{}, errors.New("failed to create slack app: slack returned no credentials")
	}
	return CreatedApp{
		AppID:         resp.AppId,
		ClientID:      resp.Credentials.ClientId,
		ClientSecret:  resp.Credentials.ClientSecret,
		SigningSecret: resp.Credentials.SigningSecret,
	}, nil
}

// SetIcon sets an app's icon.
func (s *SlackAPI) SetIcon(ctx context.Context, configToken, appID string, png []byte) error {
	err := s.client.SetAppIconContext(ctx, configToken, appID, slack.SetAppIconParameters{File: bytes.NewReader(png), Filename: "icon.png"})
	if err != nil {
		return fmt.Errorf("failed to set icon of slack app %s: %w", appID, err)
	}
	return nil
}

// ExchangeCode finishes an OAuth install.
func (s *SlackAPI) ExchangeCode(ctx context.Context, clientID, clientSecret, code, redirectURI string) (Installation, error) {
	var opts []slack.OAuthOption
	if s.apiURL != "" {
		opts = append(opts, slack.OAuthOptionAPIURL(s.apiURL))
	}
	resp, err := slack.GetOAuthV2ResponseContext(ctx, s.httpClient, clientID, clientSecret, code, redirectURI, opts...)
	if err != nil {
		return Installation{}, fmt.Errorf("failed to finish slack install: %w", err)
	}
	if resp.TokenType != "bot" || !strings.HasPrefix(resp.AccessToken, "xoxb-") {
		return Installation{}, errors.New("failed to finish slack install: slack returned no bot token")
	}
	return Installation{
		BotToken: resp.AccessToken,
		TeamID:   resp.Team.ID,
		TeamName: resp.Team.Name,
		AppID:    resp.AppID,
		UserID:   resp.AuthedUser.ID,
	}, nil
}
