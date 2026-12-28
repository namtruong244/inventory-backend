package app_test

import (
	"net/http"
	"sync"
	"testing"
)

func itemQty(t *testing.T, c *client, item string) float64 {
	t.Helper()
	out := expect(t, c, "GET", "/items/"+item, nil, 200)
	return out["data"].(map[string]any)["quantity"].(float64)
}

// The stock of a wholly lent item is frozen until it is returned.
func TestIntegration_LentItemQuantityIsLocked(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "lq-"+s+"@example.com")
	item := newItem(t, a, newBox(t, a, "LQ-"+s, nil), map[string]any{"quantity": 10})
	loan := id(expect(t, a, "POST", "/lending/lend", map[string]any{"itemId": item, "borrowerName": "An"}, 201))

	expect(t, a, "PUT", "/items/"+item, map[string]any{"quantity": 2}, 409)
	expect(t, a, "PATCH", "/items/"+item+"/quantity", map[string]any{"delta": -3}, 409)
	expect(t, a, "PATCH", "/items/"+item+"/quantity", map[string]any{"quantity": 50}, 409)
	// Other edits still work, also when the client sends the unchanged quantity along.
	expect(t, a, "PUT", "/items/"+item, map[string]any{"name": "Renamed", "quantity": 10}, 200)

	expect(t, a, "POST", "/lending/"+loan+"/return", nil, 200)
	if q := itemQty(t, a, item); q != 10 {
		t.Errorf("quantity after return = %v, want 10", q)
	}
	expect(t, a, "PUT", "/items/"+item, map[string]any{"quantity": 2}, 200)
}

func TestIntegration_LendingTooLittleIsRejected(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "tl-"+s+"@example.com")
	item := newItem(t, a, newBox(t, a, "TL-"+s, nil), map[string]any{"quantity": 10})
	expect(t, a, "POST", "/lending/lend", map[string]any{"itemId": item, "borrowerName": "Bo", "quantity": 0.001}, 400)
	expect(t, a, "DELETE", "/items/"+item, nil, 200)
}

// Lending never changes what the user owns, so the estimated value stays put.
func TestIntegration_EstimatedValueCountsPartialLoans(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "ev-"+s+"@example.com")
	item := newItem(t, a, newBox(t, a, "EV-"+s, nil), map[string]any{"quantity": 10, "purchasePrice": 100})
	check := func(when string) {
		t.Helper()
		out := expect(t, a, "GET", "/reports/inventory-health", nil, 200)
		if v := out["data"].(map[string]any)["totalEstimatedValue"].(float64); v != 1000 {
			t.Errorf("%s: value = %v, want 1000", when, v)
		}
	}
	lend := func(qty float64) string {
		return id(expect(t, a, "POST", "/lending/lend", map[string]any{"itemId": item, "borrowerName": "Bo", "quantity": qty}, 201))
	}
	check("before")
	one, two := lend(4), lend(1.5)
	check("two partial loans")
	expect(t, a, "POST", "/lending/"+one+"/return", nil, 200)
	expect(t, a, "POST", "/lending/"+two+"/return", nil, 200)
	check("returned")
	lend(10)
	check("wholly lent")
}

func TestIntegration_MoveBoxNeedsExplicitParent(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "mb-"+s+"@example.com")
	parent := newBox(t, a, "MP-"+s, nil)
	child := newBox(t, a, "MC-"+s, parent)
	parentOf := func() any {
		out := expect(t, a, "GET", "/boxes/"+child, nil, 200)
		return out["data"].(map[string]any)["box"].(map[string]any)["parentId"]
	}
	move := "/boxes/" + child + "/move"
	expect(t, a, "PATCH", move, map[string]any{}, 400)
	expect(t, a, "PATCH", move, map[string]any{"parentId": parent}, 400)
	expect(t, a, "PATCH", move, map[string]any{"newParentId": "nope"}, 400)
	if parentOf() != parent {
		t.Fatalf("a rejected move changed the parent to %v", parentOf())
	}
	expect(t, a, "PATCH", move, map[string]any{"newParentId": nil}, 200)
	if parentOf() != nil {
		t.Errorf("null must move to the root, got %v", parentOf())
	}
	expect(t, a, "PATCH", move, map[string]any{"newParentId": parent}, 200)
	if parentOf() != parent {
		t.Errorf("parent = %v, want %v", parentOf(), parent)
	}
}

func TestIntegration_ParallelCategoryCreateMakesOne(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "pc-"+s+"@example.com")
	codes := make([]int, 10)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = a.do("POST", "/categories", map[string]any{"name": "Trùng"})
		}()
	}
	wg.Wait()
	created := 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
		default:
			t.Errorf("unexpected status %d", c)
		}
	}
	if created != 1 {
		t.Errorf("created = %d, want 1 (%v)", created, codes)
	}
}
