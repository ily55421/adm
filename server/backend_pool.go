package server

import "encoding/json"

type providerResponse struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	BaseURL  string      `json:"base_url,omitempty"`
	Type     string      `json:"type"`
	APIKey   string      `json:"api_key,omitempty"`
	Discover *bool       `json:"discover_models,omitempty"`
	Models   []ModelInfo `json:"models"`
}

func (p Provider) MarshalJSON() ([]byte, error) {
	var discover *bool
	if p.DiscoverSet {
		discover = &p.Discover
	}
	models := p.Models
	if models == nil {
		models = []ModelInfo{}
	}
	return json.Marshal(providerResponse{
		ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, Type: p.Type,
		APIKey: p.APIKey, Discover: discover, Models: models,
	})
}
