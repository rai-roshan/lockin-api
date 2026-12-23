package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/auth"
	"lockin-api/internal/httpapi"
)

type categoryHarness struct {
	db     *pgxpool.Pool
	svc    *auth.Service
	login  func() (uuid.UUID, string)
	call   func(method, path, token string, body any) *httptest.ResponseRecorder
	expect func(w *httptest.ResponseRecorder, status int, code string)
}

func newCategoryHarness(t *testing.T) categoryHarness {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err = auth.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(db, nil, auth.NewPostgresSessions(db, 90*24*time.Hour), 10*24*time.Hour)
	login := func() (uuid.UUID, string) {
		t.Helper()
		owner, token := uuid.New(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		if _, err := db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,now()+interval '90 days')", owner, uuid.New(), hash[:]); err != nil {
			t.Fatal(err)
		}
		return owner, token
	}
	handler := httpapi.New(svc, httpapi.Limits{})
	call := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var encoded bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&encoded).Encode(body)
		}
		req := httptest.NewRequest(method, path, &encoded)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	expect := func(w *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("got %d, want %d: %s", w.Code, status, w.Body)
		}
		if code != "" {
			var e struct {
				Code      string
				RequestID uuid.UUID
			}
			if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Code != code || e.RequestID == uuid.Nil {
				t.Fatalf("unexpected error envelope: %s", w.Body)
			}
		}
	}
	return categoryHarness{db, svc, login, call, expect}
}

func TestFocusCategoriesAndQueuedSessions(t *testing.T) {
	h := newCategoryHarness(t)
	ctx, svc, call, expect := context.Background(), h.svc, h.call, h.expect
	ownerID, owner := h.login()
	otherID, other := h.login()
	const collection = "/v1/focus-categories"
	categoryID := uuid.New()
	resource := collection + "/" + categoryID.String()
	body := map[string]string{"id": categoryID.String(), "name": " Reading "}
	results := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- call(http.MethodPost, collection, owner, body) }()
	}
	first, second := <-results, <-results
	if first.Code == 200 {
		first, second = second, first
	}
	expect(first, 201, "")
	expect(second, 200, "")
	if first.Body.String() != second.Body.String() {
		t.Fatal("creation retry changed the resource")
	}
	expect(call(http.MethodPost, collection, owner, map[string]string{"id": uuid.NewString(), "name": "reading"}), 409, "CATEGORY_CONFLICT")
	expect(call(http.MethodPatch, resource, other, map[string]string{"name": "Other"}), 404, "CATEGORY_NOT_FOUND")
	expect(call(http.MethodPatch, resource, owner, map[string]string{"name": "  "}), 422, "INVALID_CATEGORY")

	start := time.Now().UTC().Truncate(time.Second)
	session := uuid.NewString()
	// Syncing a session with another user's category should fail.
	otherResult, err := svc.Sync(ctx, otherID.String(), auth.SyncRequest{Sessions: []auth.SyncSession{{
		ClientID: uuid.NewString(), Name: "Reading", CategoryID: &categoryID, StartedAt: start,
		EndedAt: start.Add(20 * time.Second), DurationSeconds: 60, CompletionReason: "finish_early",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if otherResult.Sessions[0].Status != "INVALID_SESSION" {
		t.Fatalf("expected INVALID_SESSION, got %s", otherResult.Sessions[0].Status)
	}

	expect(call(http.MethodPatch, resource, owner, map[string]string{"name": "Study"}), 200, "")
	archived := call(http.MethodPatch, resource, owner, map[string]bool{"archived": true})
	expect(archived, 200, "")
	repeated := call(http.MethodPatch, resource, owner, map[string]bool{"archived": true})
	if repeated.Body.String() != archived.Body.String() || repeated.Code != 200 {
		t.Fatal("archive retry changed the resource")
	}
	if w := call(http.MethodGet, collection, owner, nil); w.Code != 200 || w.Body.String() != "{\"categories\":[]}\n" {
		t.Fatalf("unexpected active category list: %s", w.Body)
	}
	var listed struct{ Categories []auth.FocusCategory }
	w := call(http.MethodGet, collection+"?includeArchived=true", owner, nil)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &listed) != nil || len(listed.Categories) != 1 || listed.Categories[0].ArchivedAt == nil {
		t.Fatalf("missing archived category: %s", w.Body)
	}

	// Upload session with the category via Sync.
	syncResult, err := svc.Sync(ctx, ownerID.String(), auth.SyncRequest{Sessions: []auth.SyncSession{{
		ClientID: session, Name: "Reading", CategoryID: &categoryID, StartedAt: start,
		EndedAt: start.Add(20 * time.Second), DurationSeconds: 60, CompletionReason: "finish_early",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if syncResult.Sessions[0].Status != "ok" {
		t.Fatalf("session sync failed: %s", syncResult.Sessions[0].Status)
	}
	firstServerID := syncResult.Sessions[0].ServerID

	// Idempotent replay returns the same server_id.
	replayResult, err := svc.Sync(ctx, ownerID.String(), auth.SyncRequest{Sessions: []auth.SyncSession{{
		ClientID: session, Name: "Reading", CategoryID: &categoryID, StartedAt: start,
		EndedAt: start.Add(20 * time.Second), DurationSeconds: 60, CompletionReason: "finish_early",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if replayResult.Sessions[0].ServerID != firstServerID {
		t.Fatal("replay returned different server_id")
	}

	// Overlapping session conflicts.
	overlapResult, err := svc.Sync(ctx, ownerID.String(), auth.SyncRequest{Sessions: []auth.SyncSession{{
		ClientID: uuid.NewString(), Name: "Reading", StartedAt: start,
		EndedAt: start.Add(20 * time.Second), DurationSeconds: 60, CompletionReason: "finish_early",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if overlapResult.Sessions[0].Status != "SESSION_CONFLICT" {
		t.Fatalf("expected SESSION_CONFLICT, got %s", overlapResult.Sessions[0].Status)
	}

	history, err := svc.FocusHistory(ctx, ownerID.String(), start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339), "")
	if err != nil || len(history.Sessions) != 1 {
		t.Fatalf("unexpected history: %+v %v", history, err)
	}
	got := history.Sessions[0]
	if got.CategoryID == nil || *got.CategoryID != categoryID || got.Name != "Reading" {
		t.Fatalf("history lost category or snapshot: %+v", got)
	}

	_ = otherID
}

func TestFocusCategoryColors(t *testing.T) {
	h := newCategoryHarness(t)
	ctx, call, expect := context.Background(), h.call, h.expect
	ownerID, owner := h.login()
	const collection = "/v1/focus-categories"
	decodeCategory := func(w *httptest.ResponseRecorder) auth.FocusCategory {
		t.Helper()
		var c auth.FocusCategory
		if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
			t.Fatalf("bad category body: %s", w.Body)
		}
		return c
	}

	plainID := uuid.NewString()
	plain := call(http.MethodPost, collection, owner, map[string]string{"id": plainID, "name": "Plain"})
	expect(plain, 201, "")
	if c := decodeCategory(plain); c.Color != "blue" {
		t.Fatalf("default colour = %q, want blue", c.Color)
	}

	tealID := uuid.NewString()
	tealBody := map[string]string{"id": tealID, "name": "Study", "color": "teal"}
	teal := call(http.MethodPost, collection, owner, tealBody)
	expect(teal, 201, "")
	if c := decodeCategory(teal); c.Color != "teal" {
		t.Fatalf("created colour = %q, want teal", c.Color)
	}
	retry := call(http.MethodPost, collection, owner, tealBody)
	expect(retry, 200, "")
	if retry.Body.String() != teal.Body.String() {
		t.Fatal("same-colour retry changed the resource")
	}
	expect(call(http.MethodPost, collection, owner, map[string]string{"id": tealID, "name": "Study", "color": "pink"}), 409, "CATEGORY_CONFLICT")
	expect(call(http.MethodPost, collection, owner, map[string]string{"id": tealID, "name": "Study"}), 409, "CATEGORY_CONFLICT")

	for _, bad := range []any{"magenta", "Blue", "#324FC0", 3} {
		expect(call(http.MethodPost, collection, owner, map[string]any{"id": uuid.NewString(), "name": "Bad", "color": bad}), 422, "INVALID_CATEGORY")
	}
	resource := collection + "/" + tealID
	for _, bad := range []any{"magenta", ""} {
		expect(call(http.MethodPatch, resource, owner, map[string]any{"color": bad}), 422, "INVALID_CATEGORY")
	}
	expect(call(http.MethodPatch, resource, owner, map[string]any{}), 422, "INVALID_CATEGORY")

	before := decodeCategory(teal)
	time.Sleep(10 * time.Millisecond)
	recoloured := call(http.MethodPatch, resource, owner, map[string]string{"color": "purple"})
	expect(recoloured, 200, "")
	c := decodeCategory(recoloured)
	if c.Color != "purple" || c.Name != "Study" || !c.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("colour patch: %+v", c)
	}
	same := call(http.MethodPatch, resource, owner, map[string]string{"color": "purple"})
	expect(same, 200, "")
	if same.Body.String() != recoloured.Body.String() {
		t.Fatal("same-colour patch changed updatedAt")
	}
	both := call(http.MethodPatch, resource, owner, map[string]string{"name": "Deep work", "color": "green"})
	expect(both, 200, "")
	if c := decodeCategory(both); c.Color != "green" || c.Name != "Deep work" {
		t.Fatalf("name and colour patch: %+v", c)
	}
	renamed := call(http.MethodPatch, resource, owner, map[string]string{"name": "Deep work 2"})
	expect(renamed, 200, "")
	if c := decodeCategory(renamed); c.Color != "green" {
		t.Fatalf("rename lost colour: %+v", c)
	}

	expect(call(http.MethodPatch, resource, owner, map[string]any{"archived": true, "color": "red"}), 422, "INVALID_CATEGORY")
	archiveW := call(http.MethodPatch, resource, owner, map[string]bool{"archived": true})
	expect(archiveW, 200, "")
	if c := decodeCategory(archiveW); c.Color != "green" || c.ArchivedAt == nil {
		t.Fatalf("archive changed colour: %+v", c)
	}

	// Rows written with the new schema still read correctly.
	legacyID := uuid.New()
	var ownerIntID int64
	if err := h.db.QueryRow(ctx, "SELECT int_id FROM users WHERE id=$1", ownerID).Scan(&ownerIntID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(ctx, "INSERT INTO focus_categories(owner_int_id,id,name) VALUES($1,$2,'Legacy')", ownerIntID, legacyID); err != nil {
		t.Fatal(err)
	}
	var listedCats struct{ Categories []auth.FocusCategory }
	w := call(http.MethodGet, collection+"?includeArchived=true", owner, nil)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &listedCats) != nil {
		t.Fatalf("list: %s", w.Body)
	}
	colours := map[string]string{}
	for _, cat := range listedCats.Categories {
		colours[cat.ID.String()] = cat.Color
	}
	want := map[string]string{plainID: "blue", tealID: "green", legacyID.String(): "blue"}
	for id, colour := range want {
		if colours[id] != colour {
			t.Fatalf("category %s colour = %q, want %q (list %s)", id, colours[id], colour, w.Body)
		}
	}
	if _, err := h.db.Exec(ctx, "UPDATE focus_categories SET color='magenta' WHERE owner_int_id=$1 AND id=$2", ownerIntID, legacyID); err == nil {
		t.Fatal("database accepted an unknown colour")
	}
}
