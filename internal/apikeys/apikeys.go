// Package apikeys creates, checks and revokes API keys. A key belongs to one
// account and one profile, and works only on that profile's MCP endpoint.
package apikeys

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
)

const (
	// Prefix tells API keys apart from OAuth tokens, and helps secret scanners.
	Prefix = "pbmcp_"

	secretLength  = 43 // letters and digits, so about 256 random bits
	maxPerAccount = 50
)

var (
	// ErrInvalid means that a key does not exist, has expired, or belongs to an
	// account or profile that no longer allows it.
	ErrInvalid = errors.New("invalid API key")
	// ErrNotFound means that there is no key with this ID.
	ErrNotFound = errors.New("API key not found")
)

// Refused is a problem that the person who asked for a key may read.
type Refused string

func (e Refused) Error() string { return string(e) }

// Keys manages the keys of every profile in the config.
type Keys struct {
	app core.App
	cfg *config.Config
}

func New(app core.App, cfg *config.Config) *Keys { return &Keys{app: app, cfg: cfg} }

// Key describes a key without its secret.
type Key struct {
	ID         string    `json:"id"`
	Collection string    `json:"-"` // ID of the owner's collection
	Account    string    `json:"-"` // ID of the owner
	Name       string    `json:"name"`
	Prefix     string    `json:"prefix"`
	Profile    string    `json:"profile"`
	Scopes     []string  `json:"scopes"`
	CreatedBy  string    `json:"createdBy"`
	Created    time.Time `json:"created"`
	ExpiresAt  time.Time `json:"expiresAt"`
	LastUsed   time.Time `json:"lastUsed,omitzero"`
}

// Request asks for a new key.
type Request struct {
	Account   *core.Record
	Creator   string // config.CreatorSelf or config.CreatorSuperuser
	CreatedBy string // shown in the dashboard
	Name      string
	Days      int      // 0 means the longest that the profile allows
	Scopes    []string // empty means all scopes of the profile
}

// Create returns the new key and its secret, which cannot be read again.
func (k *Keys) Create(in Request) (string, *Key, error) {
	p := k.profileOf(in.Account)
	if p == nil || !p.Auth.APIKeys {
		return "", nil, Refused("API keys are not enabled for this account.")
	}
	if !slices.Contains(p.Auth.APIKeyCreators, in.Creator) {
		return "", nil, Refused(fmt.Sprintf("Profile %q does not let %s create API keys.", p.Name,
			map[string]string{config.CreatorSelf: "accounts", config.CreatorSuperuser: "superusers"}[in.Creator]))
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 100 {
		return "", nil, Refused("The key needs a name of at most 100 bytes.")
	}
	if in.Days == 0 {
		in.Days = p.Auth.APIKeyMaxDays
	}
	if in.Days < 1 || in.Days > p.Auth.APIKeyMaxDays {
		return "", nil, Refused(fmt.Sprintf("A key can last from 1 to %d days.", p.Auth.APIKeyMaxDays))
	}
	scopes := slices.Clone(in.Scopes)
	if len(scopes) == 0 {
		scopes = p.Scopes()
	}
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	for _, s := range scopes {
		if !slices.Contains(p.Scopes(), s) {
			return "", nil, Refused(fmt.Sprintf("Profile %q has no scope %q.", p.Name, s))
		}
	}

	secret := Prefix + security.RandomString(secretLength)
	var row *core.Record
	err := k.app.RunInTransaction(func(tx core.App) error {
		owner := dbx.HashExp{"collectionRef": in.Account.Collection().Id, "recordRef": in.Account.Id}
		// Old keys make room for new ones.
		if _, err := tx.DB().Delete(migrations.APIKeys, dbx.And(owner, dbx.NewExp("expires <= {:now}", dbx.Params{"now": time.Now().Unix()}))).Execute(); err != nil {
			return err
		}
		n, err := tx.CountRecords(migrations.APIKeys, owner)
		if err != nil {
			return err
		}
		if n >= maxPerAccount {
			return Refused(fmt.Sprintf("This account already has %d keys. Revoke one first.", n))
		}
		col, err := tx.FindCollectionByNameOrId(migrations.APIKeys)
		if err != nil {
			return err
		}
		row = core.NewRecord(col)
		row.Load(map[string]any{
			"hash": hash(secret), "tokenKeyHash": hash(in.Account.TokenKey()),
			"prefix": secret[:len(Prefix)+4], "name": name,
			"collectionRef": in.Account.Collection().Id, "recordRef": in.Account.Id,
			"profile": p.Name, "scopes": strings.Join(scopes, " "), "createdBy": in.CreatedBy,
			"expires": time.Now().AddDate(0, 0, in.Days).Unix(),
		})
		return tx.Save(row)
	})
	if err != nil {
		return "", nil, err
	}
	return secret, describe(row), nil
}

// Verify returns the caller behind a key. The caller must still compare
// Caller.Profile with the profile in use.
func (k *Keys) Verify(secret string) (*auth.Caller, error) {
	row, err := k.app.FindFirstRecordByData(migrations.APIKeys, "hash", hash(secret))
	if err != nil {
		return nil, missing(err)
	}
	account, p, err := k.owner(row)
	if err != nil {
		return nil, err
	}
	key := describe(row)
	k.touch(row)
	return &auth.Caller{
		Account: account, Profile: p.Name, Connection: key.ID, App: key.Name, ExpiresAt: key.ExpiresAt,
		Scopes: slices.DeleteFunc(key.Scopes, func(s string) bool { return !slices.Contains(p.Scopes(), s) }),
	}, nil
}

// touch saves the time of use, at most once a minute. It writes directly to
// avoid running record hooks on every request.
func (k *Keys) touch(row *core.Record) {
	now := time.Now().Unix()
	if now-int64(row.GetInt("lastUsed")) < 60 {
		return
	}
	if _, err := k.app.NonconcurrentDB().Update(migrations.APIKeys, dbx.Params{"lastUsed": now}, dbx.HashExp{"id": row.Id}).Execute(); err != nil {
		k.app.Logger().Warn("Could not save when an API key was used", "error", err)
	}
}

// List returns the working keys of an account, newest first.
func (k *Keys) List(account *core.Record) ([]*Key, error) {
	return k.list("collectionRef = {:c} && recordRef = {:r}", dbx.Params{"c": account.Collection().Id, "r": account.Id})
}

// ListAll does the same for every account.
func (k *Keys) ListAll() ([]*Key, error) { return k.list("id != ''", dbx.Params{}) }

func (k *Keys) list(filter string, params dbx.Params) ([]*Key, error) {
	params["now"] = time.Now().Unix()
	rows, err := k.app.FindRecordsByFilter(migrations.APIKeys, filter+" && expires > {:now}", "-created", 0, 0, params)
	if err != nil {
		return nil, err
	}
	keys := make([]*Key, 0, len(rows))
	for _, row := range rows {
		_, _, err := k.owner(row)
		if errors.Is(err, ErrInvalid) {
			continue
		}
		if err != nil {
			return nil, err
		}
		keys = append(keys, describe(row))
	}
	return keys, nil
}

// owner returns the account and profile of a key, or ErrInvalid if the key does
// not work any more.
func (k *Keys) owner(row *core.Record) (*core.Record, *config.Profile, error) {
	p := k.cfg.Profiles[row.GetString("profile")]
	if p == nil || !p.Auth.APIKeys || time.Now().Unix() >= int64(row.GetInt("expires")) {
		return nil, nil, ErrInvalid
	}
	account, err := k.app.FindRecordById(row.GetString("collectionRef"), row.GetString("recordRef"))
	if err != nil {
		return nil, nil, missing(err)
	}
	// The token key changes with the password. The config may have changed too.
	if hash(account.TokenKey()) != row.GetString("tokenKeyHash") || account.Collection().Name != p.AuthCollection {
		return nil, nil, ErrInvalid
	}
	return account, p, nil
}

// Revoke stops a key at once. It does not check who asks.
func (k *Keys) Revoke(id string) error {
	row, err := k.app.FindRecordById(migrations.APIKeys, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return k.app.Delete(row)
}

// Account finds an account of a profile by its ID or email address.
func (k *Keys) Account(profile, idOrEmail string) (*core.Record, error) {
	p := k.cfg.Profiles[profile]
	if p == nil {
		return nil, Refused(fmt.Sprintf("There is no profile %q.", profile))
	}
	account, err := k.app.FindRecordById(p.AuthCollection, idOrEmail)
	if errors.Is(err, sql.ErrNoRows) {
		account, err = k.app.FindAuthRecordByEmail(p.AuthCollection, idOrEmail)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Refused(fmt.Sprintf("There is no such account in %q.", p.AuthCollection))
	}
	return account, err
}

func (k *Keys) profileOf(account *core.Record) *config.Profile {
	for _, p := range k.cfg.Profiles {
		if p.AuthCollection == account.Collection().Name {
			return p
		}
	}
	return nil
}

func describe(row *core.Record) *Key {
	key := &Key{
		ID: row.Id, Collection: row.GetString("collectionRef"), Account: row.GetString("recordRef"), Name: row.GetString("name"), Prefix: row.GetString("prefix"), Profile: row.GetString("profile"),
		Scopes: strings.Fields(row.GetString("scopes")), CreatedBy: row.GetString("createdBy"),
		Created: row.GetDateTime("created").Time(), ExpiresAt: time.Unix(int64(row.GetInt("expires")), 0).UTC(),
	}
	if used := row.GetInt("lastUsed"); used > 0 {
		key.LastUsed = time.Unix(int64(used), 0).UTC()
	}
	return key
}

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalid
	}
	return err
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
