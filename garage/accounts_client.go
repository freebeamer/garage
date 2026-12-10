package garage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AccountsClient calls the accounts service's internal API.
type AccountsClient struct {
	BaseURL string // e.g. http://freebeamer-accounts:8081
	Token   string
	Client  *http.Client
}

func NewAccountsClient(baseURL, token string) *AccountsClient {
	return &AccountsClient{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, Client: &http.Client{Timeout: 10 * time.Second}}
}

// MakeOwner makes the person with this auth tuner ID the first owner of
// the garage and returns their account ID. They don't need to have
// signed in yet.
func (c *AccountsClient) MakeOwner(ctx context.Context, garageID, tunerID uuid.UUID) (uuid.UUID, error) {
	body, _ := json.Marshal(map[string]uuid.UUID{"account_id": tunerID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/internal/v1/garages/"+garageID.String()+"/owner", bytes.NewReader(body))
	if err != nil {
		return uuid.Nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Client.Do(req)
	if err != nil {
		return uuid.Nil, fmt.Errorf("accounts: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		AccountID uuid.UUID `json:"account_id"`
		Error     string    `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	switch resp.StatusCode {
	case http.StatusCreated:
		return out.AccountID, nil
	case http.StatusConflict:
		return uuid.Nil, fmt.Errorf("accounts: garage %s already has members", garageID)
	case http.StatusUnauthorized:
		return uuid.Nil, fmt.Errorf("accounts: internal token rejected")
	default:
		return uuid.Nil, fmt.Errorf("accounts: HTTP %d %s", resp.StatusCode, out.Error)
	}
}
