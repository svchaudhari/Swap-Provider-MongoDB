package mongodb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/icholy/digest"
	"github.com/pkg/errors"
)

// Service defines operations for managing MongoDB Atlas organizations.
type Service interface {
	CreateOrganization(ctx context.Context, input CreateOrganizationInput) (*Organization, APIKeyPair, error)
	GetOrganization(ctx context.Context, id string) (*Organization, error)
	UpdateOrganization(ctx context.Context, input UpdateOrganizationInput) (*Organization, error)
	DeleteOrganization(ctx context.Context, id string) error
}

// Credentials stores public/private API keys.
type Credentials struct {
	PublicKey  string `json:"publicKey"`
	PrivateKey string `json:"privateKey"`
}

// Organization represents a MongoDB Atlas organization.
type Organization struct {
	ID         string    `json:"id,omitempty"`
	Name       string    `json:"name"`
	OrgOwnerId string    `json:"orgOwnerId"`
	IsDeleted  bool      `json:"isDeleted"`
	Created    time.Time `json:"created,omitempty"`
}

// APIKey describes an API key for creation payload
type APIKey struct {
	Description string   `json:"desc"`
	Roles       []string `json:"roles"`
}

// CreateOrganizationInput specifies details for org creation.
type CreateOrganizationInput struct {
	Name    string `json:"name"`
	OwnerID string `json:"ownerId"`
	APIKey  APIKey `json:"apiKey"`
}

// UpdateOrganizationInput specifies details for org update.
type UpdateOrganizationInput struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// APIKeyPair stores public/private keys.
type APIKeyPair struct {
	PublicKey  string `json:"publicKey"`
	PrivateKey string `json:"privateKey"`
}

// Error represents an API error response.
type Error struct {
	Code   int    `json:"error"`
	Detail string `json:"detail"`
	Reason string `json:"reason"`
}

func (e Error) Error() string {
	return fmt.Sprintf("MongoDB Atlas API error %d: %s - %s", e.Code, e.Reason, e.Detail)
}

// NotFoundError signals a missing resource.
type NotFoundError struct{ Err Error }

func (e *NotFoundError) Error() string { return e.Err.Error() }

// client implements Service.
type client struct {
	httpClient  *http.Client
	baseURL     string
	credentials Credentials
}

// NewService returns a new MongoDB client.
func NewService(creds Credentials) Service {
	transport := &digest.Transport{Username: creds.PublicKey, Password: creds.PrivateKey}
	return &client{
		httpClient:  &http.Client{Timeout: 30 * time.Second, Transport: transport},
		baseURL:     "https://cloud.mongodb.com/api/atlas/v1.0",
		credentials: creds,
	}
}

// ErrNotFound standard error for missing resources.
var ErrNotFound = errors.New("not found")

func IsNotFoundError(err error) bool { _, ok := err.(*NotFoundError); return ok }

// CreateOrgPayload allows to serialize combined org + API key request
type CreateOrgPayload struct {
	Name       string `json:"name"`
	OrgOwnerID string `json:"orgOwnerId"`
	APIKey     APIKey `json:"apiKey"`
}

// CreateOrgResponse contains both org + API key
type CreateOrgResponse struct {
	APIKey struct {
		ID         string `json:"id"`
		PrivateKey string `json:"privateKey"`
		PublicKey  string `json:"publicKey"`
	} `json:"apiKey"`
	Organization struct {
		ID        string `json:"id"`
		IsDeleted bool   `json:"isDeleted"`
		Name      string `json:"name"`
	} `json:"organization"`
}

func (c *client) CreateOrganization(ctx context.Context, input CreateOrganizationInput) (*Organization, APIKeyPair, error) {
	if input.Name == "" {
		return nil, APIKeyPair{}, errors.New("organization name cannot be empty")
	}
	if input.OwnerID == "" {
		return nil, APIKeyPair{}, errors.New("organization ownerID cannot be empty")
	}

	payload := CreateOrgPayload{
		Name:       input.Name,
		OrgOwnerID: input.OwnerID,
		APIKey:     input.APIKey,
	}

	orgResp := &CreateOrgResponse{}
	if err := c.makeRequest(ctx, http.MethodPost, "/orgs", payload, orgResp); err != nil {
		return nil, APIKeyPair{}, errors.Wrap(err, "cannot create organization")
	}

	org := &Organization{
		ID:         orgResp.Organization.ID,
		Name:       orgResp.Organization.Name,
		OrgOwnerId: input.OwnerID,
		IsDeleted:  orgResp.Organization.IsDeleted,
	}

	keys := APIKeyPair{
		PublicKey:  orgResp.APIKey.PublicKey,
		PrivateKey: orgResp.APIKey.PrivateKey,
	}

	return org, keys, nil
}

func (c *client) GetOrganization(ctx context.Context, id string) (*Organization, error) {
	org := &Organization{}
	if err := c.makeRequest(ctx, http.MethodGet, fmt.Sprintf("/orgs/%s", id), nil, org); err != nil {
		return nil, err
	}
	return org, nil
}

func (c *client) UpdateOrganization(ctx context.Context, input UpdateOrganizationInput) (*Organization, error) {
	org := &Organization{}
	payload := map[string]interface{}{}
	if input.Name != "" {
		payload["name"] = input.Name
	}
	if err := c.makeRequest(ctx, http.MethodPatch, fmt.Sprintf("/orgs/%s", input.ID), payload, org); err != nil {
		return nil, err
	}
	return org, nil
}

func (c *client) DeleteOrganization(ctx context.Context, id string) error {
	return c.makeRequest(ctx, http.MethodDelete, fmt.Sprintf("/orgs/%s", id), nil, nil)
}

func (c *client) makeRequest(ctx context.Context, method, endpoint string, payload interface{}, result interface{}) error {
	url := c.baseURL + endpoint
	var body io.Reader
	if payload != nil {
		j, err := json.Marshal(payload)
		if err != nil {
			return errors.Wrap(err, "marshal payload")
		}
		body = strings.NewReader(string(j))
	}

	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return errors.Wrap(err, "create HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(resp.Body)
		var apiErr Error
		if err := json.Unmarshal(raw, &apiErr); err != nil {
			return errors.Errorf("HTTP %d: %s", resp.StatusCode, resp.Status)
		}
		if resp.StatusCode == 404 {
			return &NotFoundError{Err: apiErr}
		}
		return apiErr
	}

	if result != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return errors.Wrap(err, "decode response")
		}
	}
	return nil
}
