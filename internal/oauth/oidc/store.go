package oidc

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/luikyv/go-oidc/pkg/goidc"

	"github.com/xprees/pocketbase-mcp/internal/migrations"
)

// Keys in Grant.Store. The consent step fills them in.
const (
	keyCollection = "collection" // ID of the account's collection
	keyTokenKey   = "tokenKey"   // hash of the account's token key
	keyProfile    = "profile"
	keyClientName = "clientName"
	keyVersion    = "version" // set on load, never stored in the document
)

const (
	kindAccess      = "access"
	kindUsedRefresh = "usedRefresh"
)

// store keeps the library's objects in PocketBase system collections. Each row
// holds the object as JSON, plus columns for lookups. Secrets are stored only as
// hashes.
type store struct {
	app        core.App
	reuseGrace time.Duration
	accessTTL  time.Duration
}

var (
	_ goidc.AuthManager         = store{}
	_ goidc.RefreshTokenManager = store{}
	_ goidc.OpaqueTokenManager  = store{}
	_ goidc.CIMDManager         = store{}
)

func hash(s string) string {
	if s == "" {
		return ""
	}
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// find returns the row where field equals value, or goidc.ErrNotFound.
func (s store) find(collection, field, value string) (*core.Record, error) {
	if value == "" {
		return nil, goidc.ErrNotFound
	}
	r, err := s.app.FindFirstRecordByData(collection, field, value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, goidc.ErrNotFound
	}
	return r, err
}

// upsert saves the row with this hash, creating it when needed.
func (s store) upsert(collection, hash string, data map[string]any) error {
	r, err := s.find(collection, "hash", hash)
	if errors.Is(err, goidc.ErrNotFound) {
		r, err = s.newRecord(collection)
	}
	if err != nil {
		return err
	}
	r.Load(data)
	r.Set("hash", hash)
	return s.app.Save(r)
}

func (s store) newRecord(collection string) (*core.Record, error) {
	c, err := s.app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	return core.NewRecord(c), nil
}

// Limits on what is stored, because strangers and apps cause it.
const (
	maxSessions     = 5000
	maxClients      = 1000
	maxClientDoc    = 16 << 10
	maxGrants       = 50   // for each account
	maxAccessTokens = 100  // for each grant. They last minutes
	maxUsedRefresh  = 5000 // for each grant. An app makes about 3000 in 30 days
)

// trim deletes the oldest rows beyond keep. The rows are found by their order of
// creation. Tokens of a deleted grant do not work, and cleanup removes them.
func (s store) trim(collection string, keep int64, where dbx.Expression) error {
	old := s.app.DB().Select("id").From(collection).Where(where).OrderBy("_rowid_ DESC").Limit(-1).Offset(keep)
	query := old.Build()
	_, err := s.app.DB().NewQuery("DELETE FROM {{" + collection + "}} WHERE [[id]] IN (" + query.SQL() + ")").Bind(query.Params()).Execute()
	return err
}

// Sessions: a consent page that is open in a browser.

func (s store) SaveSession(_ context.Context, a *goidc.AuthnSession) error {
	key := hash(a.ID)
	if a.Status != goidc.StatusPending {
		// Finished, so it must not be usable again. Of two simultaneous approvals,
		// only one finds the row.
		res, err := s.app.DB().Delete(migrations.OAuthSessions, dbx.HashExp{"hash": key}).Execute()
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 && a.Status == goidc.StatusSuccess {
			return goidc.WrapError(goidc.ErrorCodeInvalidRequest, "this page was already used", errors.New("the session was finished by another request"))
		}
		return err
	}
	doc := *a
	doc.ID = ""
	if err := s.upsert(migrations.OAuthSessions, key, map[string]any{"expires": a.ExpiresAt, "doc": doc}); err != nil {
		return err
	}
	return s.trim(migrations.OAuthSessions, maxSessions, nil)
}

func (s store) Session(_ context.Context, id string) (*goidc.AuthnSession, error) {
	r, err := s.find(migrations.OAuthSessions, "hash", hash(id))
	if err != nil {
		return nil, err
	}
	a := &goidc.AuthnSession{}
	if err := r.UnmarshalJSONField("doc", a); err != nil {
		return nil, err
	}
	a.ID = id
	return a, nil
}

// Clients: a cache of client documents.

func (s store) SaveClient(ctx context.Context, c *goidc.Client) error {
	doc := *c
	doc.RedirectURIs = withoutLoopbackPort(ctx, c.RedirectURIs)
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(raw) > maxClientDoc {
		return goidc.WrapError(goidc.ErrorCodeInvalidClient, "the app's document is too large", fmt.Errorf("it has %d bytes", len(raw)))
	}
	if err := s.upsert(migrations.OAuthClients, hash(c.ID), map[string]any{"clientId": c.ID, "expires": c.ExpiresAt, "doc": types.JSONRaw(raw)}); err != nil {
		return err
	}
	return s.trim(migrations.OAuthClients, maxClients, nil)
}

func (s store) Client(ctx context.Context, id string) (*goidc.Client, error) {
	r, err := s.find(migrations.OAuthClients, "hash", hash(id))
	if err != nil {
		return nil, err
	}
	c := &goidc.Client{}
	if err := r.UnmarshalJSONField("doc", c); err != nil {
		return nil, err
	}
	c.RedirectURIs = withLoopbackPort(ctx, c.RedirectURIs)
	return c, nil
}

// Access tokens.

func (s store) SaveToken(_ context.Context, t *goidc.Token) error {
	doc := *t
	doc.ID = ""
	return s.app.RunInTransaction(func(tx core.App) error {
		s := s
		s.app = tx
		// The grant can be revoked between its last save and this moment, for
		// example because its code was sent twice.
		_, err := s.find(migrations.OAuthGrants, "id", t.GrantID)
		if errors.Is(err, goidc.ErrNotFound) {
			return goidc.WrapError(goidc.ErrorCodeInvalidGrant, "invalid grant", errors.New("the grant was revoked by another request"))
		}
		if err != nil {
			return err
		}
		err = s.upsert(migrations.OAuthTokens, hash(t.ID), map[string]any{
			"kind": kindAccess, "grant": t.GrantID, "expires": t.ExpiresAt, "doc": doc,
		})
		if err != nil {
			return err
		}
		return s.trim(migrations.OAuthTokens, maxAccessTokens, dbx.HashExp{"grant": t.GrantID, "kind": kindAccess})
	})
}

func (s store) Token(_ context.Context, id string) (*goidc.Token, error) {
	r, err := s.find(migrations.OAuthTokens, "hash", hash(id))
	if err != nil {
		return nil, err
	}
	if r.GetString("kind") != kindAccess {
		return nil, goidc.ErrNotFound
	}
	t := &goidc.Token{}
	if err := r.UnmarshalJSONField("doc", t); err != nil {
		return nil, err
	}
	t.ID = id
	return t, nil
}

// Grants: an app connected to an account.

// SaveGrant writes only if nobody changed the grant since it was loaded. Of two
// simultaneous redemptions or refreshes, one therefore fails.
func (s store) SaveGrant(_ context.Context, g *goidc.Grant) error {
	if g.RevokedAt != 0 {
		return s.deleteGrant(g.ID)
	}

	version, _ := g.Store[keyVersion].(int)
	doc := *g
	doc.AuthCode, doc.RefreshToken = "", ""
	doc.Store = maps.Clone(g.Store)
	delete(doc.Store, keyVersion)
	str := func(key string) string { v, _ := g.Store[key].(string); return v }

	// Without a refresh token the grant only has to outlive its code and its
	// access token.
	expires := g.RefreshTokenExpiresAt
	if expires == 0 {
		expires = int(time.Now().Add(s.accessTTL + 10*time.Minute).Unix())
	}

	if version == 0 {
		r, err := s.newRecord(migrations.OAuthGrants)
		if err != nil {
			return err
		}
		r.Id = g.ID
		r.Load(map[string]any{
			"collectionRef": str(keyCollection), "recordRef": g.Subject, "profile": str(keyProfile),
			"clientId": g.ClientID, "clientName": str(keyClientName), "scopes": g.Scopes,
			"codeHash": hash(g.AuthCode), "refreshHash": hash(g.RefreshToken), "tokenKeyHash": str(keyTokenKey),
			"version": 1, "expires": expires, "doc": doc,
		})
		if err := s.app.Save(r); err != nil {
			return err
		}
		return s.trim(migrations.OAuthGrants, maxGrants, dbx.HashExp{"collectionRef": str(keyCollection), "recordRef": g.Subject})
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return s.app.RunInTransaction(func(tx core.App) error {
		s := s
		s.app = tx
		old, err := s.find(migrations.OAuthGrants, "id", g.ID)
		if err != nil && !errors.Is(err, goidc.ErrNotFound) {
			return err
		}
		if err != nil || old.GetInt("version") != version {
			return goidc.WrapError(goidc.ErrorCodeInvalidGrant, "invalid grant", errors.New("the grant was used or revoked by another request"))
		}

		columns := dbx.Params{
			"doc": string(raw), "version": version + 1, "expires": expires,
			"redeemed": g.AuthCodeConsumedAt != 0, "updated": types.NowDateTime().String(),
		}
		// The library leaves the token empty when it did not change.
		if refresh := hash(g.RefreshToken); refresh != "" && refresh != old.GetString("refreshHash") {
			columns["refreshHash"] = refresh
			if used := old.GetString("refreshHash"); used != "" {
				err := s.upsert(migrations.OAuthTokens, used, map[string]any{
					"kind": kindUsedRefresh, "grant": g.ID, "expires": expires, "doc": nil,
				})
				if err == nil {
					err = s.trim(migrations.OAuthTokens, maxUsedRefresh, dbx.HashExp{"grant": g.ID, "kind": kindUsedRefresh})
				}
				if err != nil {
					return err
				}
			}
		}
		if _, err := tx.DB().Update(migrations.OAuthGrants, columns, dbx.HashExp{"id": g.ID}).Execute(); err != nil {
			return err
		}
		if g.Store == nil {
			g.Store = map[string]any{}
		}
		g.Store[keyVersion] = version + 1
		return nil
	})
}

// deleteGrant also deletes its tokens, through the relation.
func (s store) deleteGrant(id string) error {
	r, err := s.find(migrations.OAuthGrants, "id", id)
	if errors.Is(err, goidc.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.app.Delete(r)
}

// account returns the grant's account, or goidc.ErrNotFound when it was deleted
// or its password or email changed since it approved the app.
func (s store) account(grant *core.Record) (*core.Record, error) {
	a, err := s.app.FindRecordById(grant.GetString("collectionRef"), grant.GetString("recordRef"))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, goidc.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !a.Collection().IsAuth() || hash(a.TokenKey()) != grant.GetString("tokenKeyHash") {
		return nil, goidc.ErrNotFound
	}
	return a, nil
}

func (s store) grant(field, value string) (*goidc.Grant, error) {
	r, err := s.find(migrations.OAuthGrants, field, value)
	if err != nil {
		return nil, err
	}
	if _, err := s.account(r); err != nil {
		return nil, err
	}
	g := &goidc.Grant{}
	if err := r.UnmarshalJSONField("doc", g); err != nil {
		return nil, err
	}
	if g.Store == nil {
		g.Store = map[string]any{}
	}
	g.Store[keyVersion] = r.GetInt("version")
	return g, nil
}

func (s store) Grant(_ context.Context, id string) (*goidc.Grant, error) {
	return s.grant("id", id)
}

func (s store) GrantByAuthCode(_ context.Context, code string) (*goidc.Grant, error) {
	return s.grant("codeHash", hash(code))
}

// GrantByRefreshToken also disconnects the app when a refresh token is used
// again: either the client or the person sending it now stole a copy.
func (s store) GrantByRefreshToken(_ context.Context, token string) (*goidc.Grant, error) {
	g, err := s.grant("refreshHash", hash(token))
	if !errors.Is(err, goidc.ErrNotFound) {
		return g, err
	}
	used, err := s.find(migrations.OAuthTokens, "hash", hash(token))
	if err != nil {
		return nil, err
	}
	if used.GetString("kind") == kindUsedRefresh && time.Since(used.GetDateTime("created").Time()) > s.reuseGrace {
		s.app.Logger().Warn("A used refresh token was sent again, so its app was disconnected", "grant", used.GetString("grant"))
		if err := s.deleteGrant(used.GetString("grant")); err != nil {
			return nil, err
		}
	}
	return nil, goidc.ErrNotFound
}

// grantsOf returns the working grants of an account, newest first. nil means
// every account.
func (s store) grantsOf(account *core.Record) ([]*core.Record, error) {
	filter, params := "redeemed = true && expires > {:now}", dbx.Params{"now": time.Now().Unix()}
	if account != nil {
		filter += " && collectionRef = {:c} && recordRef = {:r}"
		params["c"], params["r"] = account.Collection().Id, account.Id
	}
	rows, err := s.app.FindRecordsByFilter(migrations.OAuthGrants, filter, "-created", 0, 0, params)
	if err != nil {
		return nil, err
	}
	var failed error
	rows = slices.DeleteFunc(rows, func(r *core.Record) bool {
		_, err := s.account(r)
		if err != nil && !errors.Is(err, goidc.ErrNotFound) {
			failed = err
		}
		return err != nil
	})
	return rows, failed
}

// cleanup deletes everything that expired.
func (s store) cleanup() error {
	now := time.Now().Unix()
	for _, name := range []string{migrations.OAuthSessions, migrations.OAuthClients, migrations.OAuthTokens, migrations.OAuthGrants} {
		// Raw SQL skips the relation, but a token never outlives its grant by
		// more than its own lifetime, and it is useless without one.
		if _, err := s.app.NonconcurrentDB().Delete(name, dbx.NewExp("expires < {:now}", dbx.Params{"now": now})).Execute(); err != nil {
			return fmt.Errorf("clean up %s: %w", name, err)
		}
	}
	return nil
}
