package client_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func TestCatalogBuildAndList(t *testing.T) {
	r := startDaemon(t)
	ctx := ctxT(t)
	entries, err := r.c.ListBoxCatalog(ctx, false)
	if err != nil || len(entries) == 0 || entries[0].Name != "base" || entries[0].Boxes[0].Built {
		t.Fatalf("%+v %v", entries, err)
	}
	op, err := r.c.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "base"}})
	if err != nil {
		t.Fatal(err)
	}
	if final, err := op.Wait(ctx); err != nil || final.Status != api.OpSucceeded {
		t.Fatalf("%+v %v", final, err)
	}
	entries, _ = r.c.ListBoxCatalog(ctx, true)
	if b := entries[0].Boxes[0]; !b.Built || b.Outdated || b.BuiltRecipeHash != b.RecipeHash {
		t.Errorf("%+v", b)
	}
	boxes, _ := r.c.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].Name != "wei/base" || boxes[0].Catalog == nil {
		t.Errorf("%+v", boxes)
	}
	_, err = r.c.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "nosuch"}})
	if err == nil || !strings.Contains(err.Error(), "wei/base") {
		t.Errorf("%v", err)
	}
}
