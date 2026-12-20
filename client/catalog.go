package client

import (
	"context"

	"github.com/moriyoshi/wei/api"
)

// ListBoxCatalog is GET /box-catalog: the entries of the catalog of ready-made boxes and what is built of each. With checkBase
// the daemon also asks the image servers whether a built box's base image has a newer version.
func (c *Client) ListBoxCatalog(ctx context.Context, checkBase bool) ([]api.CatalogEntry, error) {
	path := "/box-catalog"
	if checkBase {
		path += "?check_base=true"
	}
	var out []api.CatalogEntry
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// ListBoxCatalogProblems is GET /box-catalog/problems: the entries of the administrator's catalog directory that the daemon left out
// when it read the directory, each with its file and the field.
func (c *Client) ListBoxCatalogProblems(ctx context.Context) ([]api.CatalogProblem, error) {
	var out []api.CatalogProblem
	err := c.do(ctx, "GET", "/box-catalog/problems", nil, &out)
	return out, err
}

// CreateCatalogBox starts the build of a box of the catalog (the operation box_create). A box built already from the same recipe
// and base image is not built again: the operation ends at once, and its last step says so. A 409 means another build runs.
func (c *Client) CreateCatalogBox(ctx context.Context, req api.CatalogBoxCreate) (*Operation, error) {
	return c.startOp(ctx, "POST", "/boxes/:create", req)
}
