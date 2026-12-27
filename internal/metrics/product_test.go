package metrics

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"
)

func TestCategoryLabelsAreLimited(t *testing.T) {
	p, err := NewProduct(noop.NewMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxCategories {
		key := fmt.Sprint("key_", i)
		if got := p.categoryLabel(key); got != key {
			t.Fatalf("got %q want %q", got, key)
		}
	}
	for category, want := range map[string]string{"one_more": otherCategory, "key_0": "key_0", "": noCategory} {
		if got := p.categoryLabel(category); got != want {
			t.Errorf("%q: got %q want %q", category, got, want)
		}
	}
}

func TestNilProductCountsNothing(t *testing.T) {
	var p *Product
	p.SignUp(context.Background())
	p.SessionSaved(context.Background(), "study", false, time.Minute)
}
