package provision_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/rest/provision"
)

func TestBoxCatalogListsTheEntries(t *testing.T) {
	e := newEnv(t, provision.Socket)
	r := e.do("GET", "/box-catalog", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	list, _ := r.body["metadata"].([]any)
	if len(list) == 0 {
		t.Fatalf("%s", r.raw)
	}
	base := list[0].(map[string]any)
	if base["name"] != "base" || base["box"] != "wei/base" || base["origin"] != "built-in" || base["supported"] != true {
		t.Errorf("%v", base)
	}
	boxes := base["boxes"].([]any)
	if len(boxes) != 2 || boxes[0].(map[string]any)["built"] != false || boxes[0].(map[string]any)["recipe_hash"] == "" {
		t.Errorf("%v", boxes)
	}
	if r := e.do("GET", "/box-catalog?check_base=true", nil); r.status != 200 {
		t.Errorf("check_base: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/box-catalog?check_base=maybe", nil); r.status != 400 || !strings.Contains(string(r.raw), "/check_base") {
		t.Errorf("a bad check_base: %d %s", r.status, r.raw)
	}
}

func TestBuildingABoxOfTheCatalogIsABoxCreateOperation(t *testing.T) {
	e := newEnv(t, provision.Socket)
	r := e.do("POST", "/boxes/:create", `{"catalog":{"name":"base"}}`)
	if r.status != 202 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	op := e.waitOp(r)
	if op["status"] != "succeeded" || op["action"] != "box_create" {
		t.Fatalf("%v", op)
	}
	list := e.do("GET", "/boxes", nil)
	items, _ := list.body["metadata"].([]any)
	found := false
	for _, it := range items {
		b := it.(map[string]any)
		if b["name"] == "wei/base" {
			found = true
			c, _ := b["catalog"].(map[string]any)
			if c["entry"] != "base" || c["recipe_hash"] == "" {
				t.Errorf("%v", b)
			}
		}
	}
	if !found {
		t.Errorf("no box wei/base in %s", list.raw)
	}
	// It is built: the catalog says so.
	cat := e.do("GET", "/box-catalog", nil).body["metadata"].([]any)[0].(map[string]any)
	if cat["boxes"].([]any)[0].(map[string]any)["built"] != true {
		t.Errorf("%v", cat["boxes"])
	}
}

func TestBoxCreateRefusalsNameTheField(t *testing.T) {
	e := newEnv(t, provision.Socket)
	for body, ptr := range map[string]string{
		`{"catalog":{"name":"nosuch"}}`:                    "/catalog/name",
		`{"catalog":{"name":"base","version":"9"}}`:        "/catalog/version",
		`{"catalog":{"name":"base"},"upload":"x"}`:         "/upload",
		`{"catalog":{"name":"wei/base"}}`:                  "/catalog/name",
		`{"catalog":{"name":"base","type":"lxc"}}`:         "/catalog/type",
		`{"catalog":{"name":"base","unknown_field":true}}`: "/catalog/unknown_field",
	} {
		r := e.do("POST", "/boxes/:create", body)
		if r.status != 400 {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
			continue
		}
		found := false
		for _, f := range r.fields() {
			found = found || f["pointer"] == ptr
		}
		if !found {
			t.Errorf("%s: no field %s in %s", body, ptr, r.raw)
		}
	}
	// the unknown name lists the ones there are
	r := e.do("POST", "/boxes/:create", `{"catalog":{"name":"nosuch"}}`)
	if !strings.Contains(string(r.raw), "wei/base") {
		t.Errorf("%s", r.raw)
	}
}
