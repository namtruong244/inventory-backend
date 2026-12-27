package app_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func suffixFor(t *testing.T) string { return t.Name() + "-" + os.Getenv("INTEGRATION_RUN") }

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func newBox(t *testing.T, c *client, label string, parent any) string {
	t.Helper()
	code, out := c.do("POST", "/boxes", map[string]any{"name": "Box", "type": "box", "label": label, "parentId": parent})
	if code != http.StatusCreated {
		t.Fatalf("create box: %d %v", code, out)
	}
	return id(out)
}

func newItem(t *testing.T, c *client, box string, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"name": "Thing", "boxId": box, "categoryId": "Tools & Hardware"}
	for k, v := range extra {
		body[k] = v
	}
	code, out := c.do("POST", "/items", body)
	if code != http.StatusCreated {
		t.Fatalf("create item: %d %v", code, out)
	}
	return id(out)
}

func expect(t *testing.T, c *client, method, path string, body any, want int) map[string]any {
	t.Helper()
	code, out := c.do(method, path, body)
	if code != want {
		t.Errorf("%s %s = %d, want %d: %v", method, path, code, want, out)
	}
	return out
}

func TestIntegration_BadValuesAre400(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "bad-"+s+"@example.com")
	box := newBox(t, a, "BAD-"+s, nil)
	item := newItem(t, a, box, nil)
	base := func(k string, v any) map[string]any {
		m := map[string]any{"name": "x", "boxId": box, "categoryId": "Tools & Hardware"}
		m[k] = v
		return m
	}
	expect(t, a, "POST", "/items", base("name", strings.Repeat("n", 300)), 400)
	expect(t, a, "POST", "/items", base("quantity", 1e15), 400)
	expect(t, a, "POST", "/items", base("name", "a\x00b"), 400)
	expect(t, a, "POST", "/items", base("customAttributes", map[string]any{"k": "a\x00b"}), 400)
	expect(t, a, "PATCH", "/items/"+item+"/quantity", map[string]any{"quantity": 1e15}, 400)
	expect(t, a, "PATCH", "/settings", map[string]any{"currencySymbol": strings.Repeat("$", 11)}, 400)
	expect(t, a, "GET", "/items?q=%00", nil, 400)

	out := expect(t, a, "GET", "/items?boxId=nope", nil, 400)
	if errCode(out) != "INVALID_ID" {
		t.Errorf("boxId code = %q", errCode(out))
	}
	expect(t, a, "GET", "/boxes?parentId=nope", nil, 400)
}

func TestIntegration_ExpiryIgnoresGoneItems(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "exp-"+s+"@example.com")
	box := newBox(t, a, "EXP-"+s, nil)
	for _, status := range []string{"stored", "disposed", "lost", "broken"} {
		newItem(t, a, box, map[string]any{"status": status, "expiryDate": "2000-01-01"})
		newItem(t, a, box, map[string]any{"status": status, "expiryDate": "2999-01-01"})
	}
	expect(t, a, "PATCH", "/settings", map[string]any{"expiryWarningDays": 30}, 200)
	health := expect(t, a, "GET", "/reports/inventory-health", nil, 200)
	breakdown := health["data"].(map[string]any)["breakdown"].(map[string]any)
	if breakdown["expired"].(float64) != 1 {
		t.Errorf("expired = %v", breakdown["expired"])
	}
	list := expect(t, a, "GET", "/items?isExpired=true", nil, 200)
	if n := len(list["data"].([]any)); n != 1 {
		t.Errorf("isExpired returned %d", n)
	}
}

func TestIntegration_CategoryNameWithSlashAndLendNothing(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "cat-"+s+"@example.com")
	for _, name := range []string{"A/V gear", "C++/Go 100%", "plain + name"} {
		expect(t, a, "POST", "/categories", map[string]any{"name": name}, 201)
		// Encode as Dart's Uri.encodeComponent does ("+" becomes %2B, space %20).
		encoded := strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
		out := expect(t, a, "DELETE", "/categories/"+encoded, nil, 200)
		if d, _ := out["data"].(map[string]any); d["deleted"] != name {
			t.Errorf("deleted = %v, want %q", d["deleted"], name)
		}
	}
	box := newBox(t, a, "CAT-"+s, nil)
	item := newItem(t, a, box, map[string]any{"quantity": 0})
	got := expect(t, a, "GET", "/items/"+item, nil, 200)
	if q := got["data"].(map[string]any)["quantity"].(float64); q != 0 {
		t.Errorf("quantity 0 stored as %v", q)
	}
	expect(t, a, "POST", "/lending/lend", map[string]any{"itemId": item, "borrowerName": "Bo"}, 400)
	one := newItem(t, a, box, nil)
	expect(t, a, "POST", "/lending/lend", map[string]any{"itemId": one, "borrowerName": "  "}, 400)
}

// A restored item may name a deleted category and must stay editable.
func TestIntegration_RestoredItemWithDeletedCategory(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "rc-"+s+"@example.com")
	expect(t, a, "POST", "/categories", map[string]any{"name": "Temp"}, 201)
	item := newItem(t, a, newBox(t, a, "RC-"+s, nil), map[string]any{"categoryId": "Temp"})
	expect(t, a, "DELETE", "/items/"+item, nil, 200)
	expect(t, a, "DELETE", "/categories/Temp", nil, 200)
	expect(t, a, "POST", "/trash/items/"+item+"/restore", nil, 200)
	expect(t, a, "PUT", "/items/"+item, map[string]any{"name": "Renamed", "categoryId": "temp"}, 200)
}

func TestIntegration_PurgeParentOfSeparatelyTrashedBox(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "pp-"+s+"@example.com")
	for i, purge := range []func(parent string){
		func(parent string) { expect(t, a, "DELETE", "/trash/boxes/"+parent, nil, 200) },
		func(string) { expect(t, a, "DELETE", "/trash", nil, 200) },
	} {
		parent := newBox(t, a, "P"+s+strings.Repeat("i", i), nil)
		child := newBox(t, a, "C"+s+strings.Repeat("i", i), parent)
		kept := newItem(t, a, child, nil)
		loose := newItem(t, a, parent, nil)
		expect(t, a, "DELETE", "/items/"+loose, nil, 200)
		expect(t, a, "DELETE", "/boxes/"+child+"?cascade=true", nil, 200)
		expect(t, a, "DELETE", "/boxes/"+parent, nil, 200)
		purge(parent)
		expect(t, a, "POST", "/trash/items/"+loose+"/restore", nil, 404)
		if i == 0 {
			out := expect(t, a, "POST", "/trash/boxes/"+child+"/restore", nil, 200)
			got := expect(t, a, "GET", "/boxes/"+child, nil, 200)
			box := got["data"].(map[string]any)["box"].(map[string]any)
			if box["parentId"] != nil {
				t.Errorf("child must be a root, got %v %v", box["parentId"], out)
			}
			expect(t, a, "GET", "/items/"+kept, nil, 200)
		}
	}
}

// Empty with a cutoff purges an older child box while its newer parent stays.
func TestIntegration_EmptyWithCutoff(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "ec-"+s+"@example.com")
	parent := newBox(t, a, "EP"+s, nil)
	child := newBox(t, a, "EC"+s, parent)
	expect(t, a, "DELETE", "/boxes/"+child, nil, 200)
	expect(t, a, "DELETE", "/boxes/"+parent, nil, 200)
	out := expect(t, a, "DELETE", "/trash?olderThanDays=1", nil, 200)
	if n := out["data"].(map[string]any)["removed"].(float64); n != 0 {
		t.Errorf("fresh trash removed: %v", n)
	}
}

func TestIntegration_PurgeDeletesOnlyUnsharedFiles(t *testing.T) {
	r := newRouter(t)
	s := suffixFor(t)
	a := register(t, r, "pf-"+s+"@example.com")
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	upload := func() string {
		code, out := a.upload("a.png", png)
		if code != http.StatusOK {
			t.Fatalf("upload: %d %v", code, out)
		}
		return out["data"].(map[string]any)["url"].(string)
	}
	served := func(fileURL string) bool {
		u, err := url.Parse(fileURL)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", u.Path, nil))
		return w.Code == http.StatusOK
	}
	box := newBox(t, a, "PF"+s, nil)
	purgers := map[string]func(item string){
		"item": func(item string) {
			expect(t, a, "DELETE", "/items/"+item, nil, 200)
			expect(t, a, "DELETE", "/trash/items/"+item, nil, 200)
		},
		"empty": func(item string) {
			expect(t, a, "DELETE", "/items/"+item, nil, 200)
			expect(t, a, "DELETE", "/trash", nil, 200)
		},
	}
	for name, purge := range purgers {
		own, receipt, shared := upload(), upload(), upload()
		newItem(t, a, box, map[string]any{"photos": []string{shared}})
		item := newItem(t, a, box, map[string]any{"photos": []string{own, shared}, "receiptPhotos": []string{receipt}})
		if !served(own) {
			t.Fatalf("upload not served: %s", own)
		}
		purge(item)
		if served(own) || served(receipt) {
			t.Errorf("%s: purged item's files still served", name)
		}
		if !served(shared) {
			t.Errorf("%s: shared file was deleted", name)
		}
	}
	photo := upload()
	doomed := newBox(t, a, "PFB"+s, nil)
	newItem(t, a, doomed, map[string]any{"photos": []string{photo}})
	expect(t, a, "DELETE", "/boxes/"+doomed+"?cascade=true", nil, 200)
	expect(t, a, "DELETE", "/trash/boxes/"+doomed, nil, 200)
	if served(photo) {
		t.Error("box purge left the file behind")
	}
}
