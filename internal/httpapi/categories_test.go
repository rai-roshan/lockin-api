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

func TestFocusCategoriesAndQueuedSessions(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = auth.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	svc, err := auth.New(db, nil, make([]byte, 32), "")
	if err != nil {
		t.Fatal(err)
	}
	login := func() string {
		t.Helper()
		owner, token := uuid.New(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		if _, err := db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO logins(user_id,installation,device_key,access_hash,refresh_hash,access_until,refresh_until)
		    VALUES($1,$2,'test',$3,$4,now()+interval '1 hour',now()+interval '1 day')`, owner, uuid.New(), hash[:], []byte(uuid.NewString())); err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner, other := login(), login()
	handler := httpapi.New(svc)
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
	name, duration := "Reading", int64(60)
	session := uuid.NewString()
	batch := auth.Batch{Events: []auth.FocusEvent{
		{ID: uuid.New(), Sequence: 1, Action: "create_start", Timestamp: start, Name: &name, Duration: &duration, CategoryID: &categoryID},
		{ID: uuid.New(), Sequence: 2, Action: "finish_early", Timestamp: start.Add(20 * time.Second)},
	}}
	upload := "/v1/focus-sessions/" + session + "/events"
	expect(call(http.MethodPost, upload, other, batch), 422, "INVALID_SESSION_BATCH")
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
	receipt := call(http.MethodPost, upload, owner, batch)
	expect(receipt, 200, "")
	retried := call(http.MethodPost, upload, owner, batch)
	if retried.Code != 200 || retried.Body.String() != receipt.Body.String() {
		t.Fatalf("queued batch retry did not recover its receipt: %s", retried.Body)
	}
	batch.Events[0].CategoryID = nil
	expect(call(http.MethodPost, upload, owner, batch), 409, "SESSION_CONFLICT")
	history, err := svc.FocusHistory(ctx, owner, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339), "")
	if err != nil || len(history.Sessions) != 1 {
		t.Fatalf("unexpected history: %+v %v", history, err)
	}
	got := history.Sessions[0]
	if got.CategoryID == nil || *got.CategoryID != categoryID || got.Name != "Reading" {
		t.Fatalf("history lost category or snapshot: %+v", got)
	}
}
