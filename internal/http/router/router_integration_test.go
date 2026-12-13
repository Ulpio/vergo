//go:build integration

package router_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Ulpio/vergo/internal/auth"
	"github.com/Ulpio/vergo/internal/domain/webhook"
	"github.com/Ulpio/vergo/internal/http/router"
	"github.com/Ulpio/vergo/internal/pkg/config"
	"github.com/Ulpio/vergo/internal/pkg/testutil"
	"github.com/Ulpio/vergo/internal/repo"
)

type api struct {
	t  *testing.T
	h  http.Handler
	db *sql.DB
}

type account struct{ id, email, token, org string }

func newAPI(t *testing.T, env string, opts ...func(*config.Config)) *api {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := testutil.PGContainer(t)
	cfg := config.Config{
		AppEnv: env, JWTAccessSecret: "a", JWTRefreshSecret: "r",
		JWTAccessTTLMinutes: 5, JWTRefreshTTLDays: 1,
		S3Region: "us-east-1", S3Bucket: "vergo-test", S3Endpoint: "http://s3.test",
		S3ForcePathStyle: true, S3AccessKeyID: "k", S3SecretAccessKey: "s",
	}
	for _, o := range opts {
		o(&cfg)
	}
	e := gin.New()
	router.Register(e.Group("/v1"), cfg, db)
	return &api{t: t, h: e, db: db}
}

func (a *api) do(method, path, token, org string, body any) (int, map[string]any) {
	a.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "/v1"+path, r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if org != "" {
		req.Header.Set("X-Org-ID", org)
	}
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (a *api) expect(want int, method, path, token, org string, body any) map[string]any {
	a.t.Helper()
	code, out := a.do(method, path, token, org, body)
	if code != want {
		a.t.Errorf("%s %s = %d %v, want %d", method, path, code, out, want)
	}
	return out
}

func (a *api) signup(email string) account {
	a.t.Helper()
	out := a.expect(201, "POST", "/auth/signup", "", "", gin.H{"email": email, "password": "secret123"})
	return account{id: out["user"].(map[string]any)["id"].(string), email: email, token: out["access_token"].(string)}
}

func (a *api) owner(email string) account {
	a.t.Helper()
	u := a.signup(email)
	u.org = a.expect(201, "POST", "/orgs", u.token, "", gin.H{"name": email})["id"].(string)
	return u
}

func (a *api) addMember(owner, u account, role string) {
	a.t.Helper()
	a.expect(204, "POST", "/orgs/"+owner.org+"/members", owner.token, owner.org, gin.H{"user_id": u.id, "role": role})
}

func (a *api) role(org, user string) string {
	a.t.Helper()
	var r string
	err := a.db.QueryRow(`SELECT role FROM memberships WHERE org_id=$1 AND user_id=$2`, org, user).Scan(&r)
	if err != nil && err != sql.ErrNoRows {
		a.t.Fatal(err)
	}
	return r
}

// An owner must not reach another organization by putting its ID in the URL
// while X-Org-ID still names their own.
func TestCrossTenantAccessIsDenied(t *testing.T) {
	a := newAPI(t, "test")
	mallory, victim := a.owner("mallory@test.com"), a.owner("victim@test.com")
	members := "/orgs/" + victim.org + "/members"

	a.expect(403, "POST", members, mallory.token, mallory.org, gin.H{"user_id": mallory.id, "role": "owner"})
	a.expect(403, "PATCH", members+"/"+victim.id, mallory.token, mallory.org, gin.H{"role": "member"})
	a.expect(403, "DELETE", members+"/"+victim.id, mallory.token, mallory.org, nil)
	a.expect(403, "DELETE", "/orgs/"+victim.org, mallory.token, mallory.org, nil)
	a.expect(404, "GET", "/orgs/"+victim.org, mallory.token, "", nil)

	if r := a.role(victim.org, mallory.id); r != "" {
		t.Errorf("mallory joined the victim org as %q", r)
	}
	a.expect(200, "GET", "/orgs/"+victim.org, victim.token, "", nil)
}

func TestMemberUpdateAndRemove(t *testing.T) {
	a := newAPI(t, "test")
	owner, u := a.owner("owner@test.com"), a.signup("user@test.com")
	a.addMember(owner, u, "member")
	path := "/orgs/" + owner.org + "/members/" + u.id

	a.expect(204, "PATCH", path, owner.token, owner.org, gin.H{"role": "admin"})
	if r := a.role(owner.org, u.id); r != "admin" {
		t.Errorf("role = %q, want admin", r)
	}
	a.expect(204, "DELETE", path, owner.token, owner.org, nil)
	if r := a.role(owner.org, u.id); r != "" {
		t.Errorf("still a member with role %q", r)
	}
	a.expect(404, "DELETE", path, owner.token, owner.org, nil)
}

func TestAdminCannotTakeOverOrganization(t *testing.T) {
	a := newAPI(t, "test")
	owner, admin := a.owner("owner@test.com"), a.signup("admin@test.com")
	a.addMember(owner, admin, "admin")
	members := "/orgs/" + owner.org + "/members"

	a.expect(403, "PATCH", members+"/"+admin.id, admin.token, owner.org, gin.H{"role": "owner"})
	a.expect(403, "POST", members, admin.token, owner.org, gin.H{"user_id": admin.id, "role": "owner"})
	a.expect(403, "POST", members, admin.token, owner.org, gin.H{"user_id": owner.id, "role": "member"})
	a.expect(403, "DELETE", members+"/"+owner.id, admin.token, owner.org, nil)
	a.expect(409, "DELETE", members+"/"+owner.id, owner.token, owner.org, nil)
	a.expect(422, "PATCH", members+"/"+admin.id, owner.token, owner.org, gin.H{"role": "root"})

	if r := a.role(owner.org, owner.id); r != "owner" {
		t.Errorf("owner role = %q", r)
	}
}

func TestAPIKeyAuthenticatesWithinItsOrg(t *testing.T) {
	a := newAPI(t, "test")
	owner, other, dev := a.owner("owner@test.com"), a.owner("other@test.com"), a.signup("dev@test.com")
	a.addMember(owner, dev, "member")
	out := a.expect(201, "POST", "/api-keys", dev.token, owner.org, gin.H{"name": "ci"})
	key, _ := out["key"].(string)

	a.expect(201, "POST", "/projects", key, "", gin.H{"name": "from key"})
	a.expect(200, "GET", "/projects", key, owner.org, nil)
	a.expect(403, "GET", "/projects", key, other.org, nil)
	a.expect(401, "GET", "/projects", "sk_invalid", owner.org, nil)

	// A key never carries more than member rights, whoever created it.
	ownerKey, _ := a.expect(201, "POST", "/api-keys", owner.token, owner.org, gin.H{"name": "own"})["key"].(string)
	a.expect(403, "DELETE", "/orgs/"+owner.org, ownerKey, "", nil)

	// Removing the person revokes what their keys can reach.
	a.expect(204, "DELETE", "/orgs/"+owner.org+"/members/"+dev.id, owner.token, owner.org, nil)
	a.expect(403, "GET", "/projects", key, "", nil)
}

func TestAPIKeyManagementNeedsASession(t *testing.T) {
	a := newAPI(t, "test")
	owner, dev, peer := a.owner("owner@test.com"), a.signup("dev@test.com"), a.signup("peer@test.com")
	a.addMember(owner, dev, "member")
	a.addMember(owner, peer, "member")
	create := func(u account) (string, string) {
		out := a.expect(201, "POST", "/api-keys", u.token, owner.org, gin.H{"name": "k"})
		return out["id"].(string), out["key"].(string)
	}
	id, key := create(dev)
	ownerID, _ := create(owner)

	// A leaked key must not be able to mint a replacement for itself.
	a.expect(403, "POST", "/api-keys", key, "", gin.H{"name": "again"})
	a.expect(403, "GET", "/api-keys", key, "", nil)
	a.expect(403, "DELETE", "/api-keys/"+id, key, "", nil)

	a.expect(404, "DELETE", "/api-keys/"+id, peer.token, owner.org, nil)
	a.expect(404, "DELETE", "/api-keys/"+ownerID, dev.token, owner.org, nil)
	a.expect(204, "DELETE", "/api-keys/"+id, dev.token, owner.org, nil)
	id, _ = create(dev)
	a.expect(204, "DELETE", "/api-keys/"+id, owner.token, owner.org, nil)
}

func TestWebhookDestinationsAreRestricted(t *testing.T) {
	a := newAPI(t, "test")
	owner, dev := a.owner("owner@test.com"), a.signup("dev@test.com")
	a.addMember(owner, dev, "member")
	ep := func(url string) gin.H { return gin.H{"url": url, "events": []string{"member.added"}} }

	a.expect(403, "POST", "/webhooks/endpoints", dev.token, owner.org, ep("https://example.com/hook"))
	for _, url := range []string{
		"http://example.com/hook", "ftp://example.com", "not a url", "https://user:pw@example.com",
		"https://127.0.0.1/x", "https://169.254.169.254/latest/meta-data", "https://10.0.0.5", "https://[::1]/x",
	} {
		a.expect(422, "POST", "/webhooks/endpoints", owner.token, owner.org, ep(url))
	}
	id := a.expect(201, "POST", "/webhooks/endpoints", owner.token, owner.org, ep("https://example.com/hook"))["id"].(string)
	a.expect(422, "PATCH", "/webhooks/endpoints/"+id, owner.token, owner.org, ep("https://127.0.0.1/x"))

	// A public-looking name that resolves to loopback is caught on connect,
	// and the caller learns nothing about the target.
	local := a.expect(201, "POST", "/webhooks/endpoints", owner.token, owner.org, ep("https://localhost:1/x"))["id"].(string)
	out := a.expect(502, "POST", "/webhooks/test?endpoint_id="+local, owner.token, owner.org, nil)
	if _, leaked := out["detail"]; leaked {
		t.Errorf("response exposes connection details: %v", out)
	}
}

func TestWebhookIsDispatchedAndSigned(t *testing.T) {
	a := newAPI(t, "test", func(c *config.Config) { c.WebhookAllowPrivate = true })
	owner := a.owner("owner@test.com")

	type call struct{ event, sig, body string }
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Header.Get("X-Webhook-Event"), r.Header.Get("X-Webhook-Signature"), string(b)})
	}))
	defer srv.Close()

	ep := a.expect(201, "POST", "/webhooks/endpoints", owner.token, owner.org,
		gin.H{"url": srv.URL, "events": []string{"project.created"}})
	secret, _ := ep["secret"].(string)
	if secret == "" {
		t.Fatal("the signing secret must be returned once, on creation")
	}

	p := a.expect(201, "POST", "/projects", owner.token, owner.org, gin.H{"name": "hooked"})
	a.expect(204, "DELETE", "/projects/"+p["id"].(string), owner.token, owner.org, nil) // not subscribed
	webhook.NewDispatcher(repo.New(a.db), true).ProcessPending()

	if len(calls) != 1 {
		t.Fatalf("got %d deliveries, want 1", len(calls))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(calls[0].body))
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); calls[0].sig != want {
		t.Errorf("signature = %q, want %q", calls[0].sig, want)
	}
	if calls[0].event != "project.created" || !strings.Contains(calls[0].body, "hooked") {
		t.Errorf("unexpected delivery %+v", calls[0])
	}
}

func TestStorageIsScopedToOrg(t *testing.T) {
	a := newAPI(t, "test")
	owner, other := a.owner("owner@test.com"), a.owner("other@test.com")
	foreign := "org/" + other.org + "/users/x/secret.pdf"

	for _, path := range []string{"/storage/presign", "/storage/presign-download", "/storage/files"} {
		body := func(bucket, key string) gin.H {
			return gin.H{"bucket": bucket, "key": key, "content_type": "application/pdf"}
		}
		a.expect(403, "POST", path, owner.token, owner.org, body("", foreign))
		a.expect(403, "POST", path, owner.token, owner.org, body("", "org/"+owner.org+"/../"+other.org+"/x"))
		a.expect(403, "POST", path, owner.token, owner.org, body("someone-elses-bucket", "a.pdf"))
	}

	out := a.expect(200, "POST", "/storage/presign", owner.token, owner.org, gin.H{"key": "a.pdf", "content_type": "application/pdf"})
	want := "org/" + owner.org + "/users/" + owner.id + "/a.pdf"
	if out["key"] != want || !strings.Contains(out["url"].(string), "/vergo-test/"+want) {
		t.Errorf("presign = %v, want key %q", out, want)
	}
	a.expect(200, "POST", "/storage/presign-download", owner.token, owner.org, gin.H{"key": want})
	a.expect(201, "POST", "/storage/files", owner.token, owner.org, gin.H{"key": want, "content_type": "application/pdf"})
}

func TestPasswordReset(t *testing.T) {
	a := newAPI(t, "dev")
	u := a.signup("user@test.com")

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	a.expect(200, "POST", "/auth/forgot-password", "", "", gin.H{"email": u.email})
	var n int
	if err := a.db.QueryRow(`SELECT count(*) FROM password_reset_tokens WHERE user_id=$1`, u.id).Scan(&n); err != nil || n != 1 {
		t.Errorf("stored tokens = %d, err = %v", n, err)
	}
	if strings.Contains(logs.String(), "reset-password?token=") {
		t.Error("the reset token was written to the logs without LOG_RESET_TOKENS")
	}

	token, err := auth.NewResetStore(repo.New(a.db)).CreateResetToken(u.id)
	if err != nil {
		t.Fatal(err)
	}
	reset := gin.H{"token": token, "new_password": "changed123"}
	a.expect(200, "POST", "/auth/reset-password", "", "", reset)
	a.expect(401, "POST", "/auth/reset-password", "", "", reset)
	a.expect(200, "POST", "/auth/login", "", "", gin.H{"email": u.email, "password": "changed123"})
}

func TestSubscriptionDefaultsToFree(t *testing.T) {
	a := newAPI(t, "test")
	owner := a.owner("owner@test.com")
	if out := a.expect(200, "GET", "/billing/subscription", owner.token, owner.org, nil); out["plan"] != "free" {
		t.Errorf("plan = %v, want free", out["plan"])
	}
}
