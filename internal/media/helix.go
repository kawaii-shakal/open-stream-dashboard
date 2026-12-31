package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

const defaultHelixBaseURL = "https://api.twitch.tv/helix"

type AuthProvider interface {
	Session() twitch.Session
	AccessToken(ctx context.Context) (string, error)
	RefreshToken(ctx context.Context) (string, error)
}

func (s *Service) helixBase() string {
	b := strings.TrimRight(strings.TrimSpace(s.opts.HelixBaseURL), "/")
	if b == "" {
		return defaultHelixBaseURL
	}
	return b
}

func (s *Service) helixClient() *http.Client {
	if s.opts.HTTPClient != nil {
		return s.opts.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (s *Service) requireManageSession(ctx context.Context) (twitch.Session, string, error) {
	if s.auth == nil {
		return twitch.Session{}, "", ErrScopeMissing
	}
	sess := s.auth.Session()
	if !sess.Active || sess.UserID == "" || !sess.HasScope(twitch.ScopeManageRedemptions) {
		return twitch.Session{}, "", ErrScopeMissing
	}
	token, err := s.auth.AccessToken(ctx)
	if err != nil || token == "" {
		return twitch.Session{}, "", ErrScopeMissing
	}
	return sess, token, nil
}

type helixRewardPayload struct {
	ID                  string `json:"id"`
	Title               string `json:"title"`
	Cost                int    `json:"cost"`
	Prompt              string `json:"prompt"`
	IsUserInputRequired bool   `json:"is_user_input_required"`
	IsEnabled           bool   `json:"is_enabled"`
}

func (s *Service) ListCustomRewards(ctx context.Context) ([]TwitchReward, error) {
	sess, token, err := s.requireManageSession(ctx)
	if err != nil {
		return nil, err
	}
	u := s.helixBase() + "/channel_points/custom_rewards?broadcaster_id=" + url.QueryEscape(sess.UserID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", sess.ClientID)
	resp, err := s.helixClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("twitch helix returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Data []helixRewardPayload `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]TwitchReward, 0, len(parsed.Data))
	for _, r := range parsed.Data {
		out = append(out, TwitchReward{
			ID:                  r.ID,
			Title:               r.Title,
			Cost:                r.Cost,
			Prompt:              r.Prompt,
			IsUserInputRequired: r.IsUserInputRequired,
			IsEnabled:           r.IsEnabled,
		})
	}
	return out, nil
}

func (s *Service) CreateCustomReward(ctx context.Context, in CreateRewardRequest) (TwitchReward, error) {
	title := clampRunes(in.Title, 45)
	if title == "" || hasControlChar(title) {
		return TwitchReward{}, fmt.Errorf("%w: invalid reward title", ErrInvalidInput)
	}
	if in.Cost < 1 || in.Cost > 1000000 {
		return TwitchReward{}, fmt.Errorf("%w: cost must be 1..1000000", ErrInvalidInput)
	}
	prompt := clampRunes(in.Prompt, 200)
	if hasControlChar(prompt) {
		return TwitchReward{}, fmt.Errorf("%w: invalid reward prompt", ErrInvalidInput)
	}
	enabled := true
	if in.IsEnabled != nil {
		enabled = *in.IsEnabled
	}
	sess, token, err := s.requireManageSession(ctx)
	if err != nil {
		return TwitchReward{}, err
	}
	payload, _ := json.Marshal(map[string]any{
		"title":                  title,
		"cost":                   in.Cost,
		"prompt":                 prompt,
		"is_user_input_required": in.IsUserInputRequired,
		"is_enabled":             enabled,
	})
	u := s.helixBase() + "/channel_points/custom_rewards?broadcaster_id=" + url.QueryEscape(sess.UserID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return TwitchReward{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", sess.ClientID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.helixClient().Do(req)
	if err != nil {
		return TwitchReward{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return TwitchReward{}, fmt.Errorf("twitch helix returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Data []helixRewardPayload `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return TwitchReward{}, err
	}
	if len(parsed.Data) == 0 {
		return TwitchReward{}, fmt.Errorf("twitch helix returned empty reward list")
	}
	r := parsed.Data[0]
	return TwitchReward{
		ID:                  r.ID,
		Title:               r.Title,
		Cost:                r.Cost,
		Prompt:              r.Prompt,
		IsUserInputRequired: r.IsUserInputRequired,
		IsEnabled:           r.IsEnabled,
	}, nil
}
