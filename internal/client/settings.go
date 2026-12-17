package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/server"
	"github.com/justin06lee/alpaca/internal/settings"
)

// Settings fetches the engine's settings as they apply to model, or to all
// models when model is "".
func (c *Client) Settings(ctx context.Context, model string) (settings.View, error) {
	path := "/api/settings"
	if model != "" {
		path += "?model=" + url.QueryEscape(model)
	}
	resp, err := c.get(ctx, path)
	if err != nil {
		return settings.View{}, err
	}
	defer resp.Body.Close()
	var view settings.View
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		return settings.View{}, fmt.Errorf("decode settings: %w", err)
	}
	return view, nil
}

// UpdateSettings sets and clears settings for model, or for all models when
// model is "", and returns them as they now stand.
func (c *Client) UpdateSettings(ctx context.Context, model string, set map[string]string, unset []string) (settings.View, error) {
	resp, err := c.post(ctx, "/api/settings", server.SettingsUpdate{Model: model, Set: set, Unset: unset})
	if err != nil {
		return settings.View{}, err
	}
	defer resp.Body.Close()
	var view settings.View
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		return settings.View{}, fmt.Errorf("decode settings: %w", err)
	}
	return view, nil
}

// Show describes an installed model in full.
func (c *Client) Show(ctx context.Context, model string) (*models.Report, error) {
	resp, err := c.get(ctx, "/api/show?model="+url.QueryEscape(model))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r models.Report
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, fmt.Errorf("decode model: %w", err)
	}
	return &r, nil
}
