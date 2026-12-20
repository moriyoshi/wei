package api

import "time"

// The catalog of ready-made boxes (docs/catalog.md, .agents/docs/design/catalogue-boxes.md). Every field is described in
// openapi.yaml.

// CatalogPrefix is what the name of every box of the built-in catalog begins with, and CatalogTeamPrefix what the boxes of the
// entries in an administrator's directory (/etc/wei/catalogs) begin with. Both are reserved for the catalog.
const (
	CatalogPrefix     = "wei/"
	CatalogTeamPrefix = "catalog/"
)

// CatalogSource names an entry of the catalog to build, in POST /boxes/:create.
type CatalogSource struct {
	// Name is the entry's name, without the prefix: "base"; a team entry's is team/NAME.
	Name string `json:"name" api:"required,pattern=catalogname"`
	// Version is one of the entry's versions; absent: its default.
	Version string `json:"version,omitempty" api:"maxlen=32,pattern=printable"`
	// Type is container or vm; absent: the entry's first type.
	Type MachineType `json:"type,omitempty"`
}

// CatalogBoxCreate is the body of POST /boxes/:create that builds a box of the catalog.
type CatalogBoxCreate struct {
	Catalog CatalogSource `json:"catalog" api:"required"`
	// Force builds the box again even when the one that is here has the same recipe and base image.
	Force bool `json:"force,omitempty"`
}

// BoxCatalogRef is what a box says of the catalog that built it.
type BoxCatalogRef struct {
	Entry      string `json:"entry"`
	RecipeHash string `json:"recipe_hash"`
}

// CatalogVersion is a version of an entry.
type CatalogVersion struct {
	Version string `json:"version"`
	Default bool   `json:"default"`
}

// CatalogBox is the state of one box of an entry: a version as a type.
type CatalogBox struct {
	Version string      `json:"version"`
	Type    MachineType `json:"type"`
	Built   bool        `json:"built"`
	BoxID   string      `json:"box_id,omitempty"`
	// RecipeHash is what the recipe is now; empty when the entry can't be built here.
	RecipeHash      string     `json:"recipe_hash"`
	BuiltRecipeHash string     `json:"built_recipe_hash,omitempty"`
	BuiltAt         *time.Time `json:"built_at,omitempty"`
	Outdated        bool       `json:"outdated"`
	Reason          string     `json:"reason,omitempty"`
}

// CatalogEntry is an entry of the catalog, with what is built of it here.
type CatalogEntry struct {
	Name        string           `json:"name"`
	Box         BoxName          `json:"box"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Licence     string           `json:"licence"`
	Upstream    string           `json:"upstream"`
	Preview     bool             `json:"preview,omitempty"`
	Origin      string           `json:"origin"`
	Types       []MachineType    `json:"types"`
	Arch        []string         `json:"arch"`
	Supported   bool             `json:"supported"`
	Egress      []string         `json:"egress"`
	Versions    []CatalogVersion `json:"versions"`
	Boxes       []CatalogBox     `json:"boxes"`
	// Service is what the entry says of the service it runs; absent for an entry that is not a service (`base`).
	Service *CatalogService `json:"service,omitempty"`
	// Lifecycle is what the entry's box knows of its application: how it is launched, how it is told ready, its hooks. Absent for an
	// entry that is not a service. The text is the entry's own: show it as text only.
	Lifecycle *LifecycleDecl `json:"lifecycle,omitempty"`
	// Parameters are what a machine made from the entry's box is asked for (`i.parameter`, the launch dialog); a service's own `password`
	// is among them, marked secret. The text is the entry's own: show it as text only.
	Parameters []Parameter `json:"parameters,omitempty"`
	// Grants are the settings the entry asks the daemon to give its machines, by name ("nesting").
	Grants []string `json:"grants,omitempty"`
	// PluginImage is the name of the plugin the entry is the image of; empty for an entry that is a box for machines. Such an entry is not
	// offered for a machine.
	PluginImage string `json:"plugin_image,omitempty"`
	// SuggestedPlugins are the plugins the entry suggests turning on in a machine made from its box (`suggested_plugins:` in the entry's file).
	SuggestedPlugins []string `json:"suggested_plugins,omitempty"`
}

// CatalogProblem is an entry of a catalog directory that was refused when the daemon read it, or the directory itself.
type CatalogProblem struct {
	// Origin is the directory; Path the file in it that has the problem (empty for the directory as a whole).
	Origin string `json:"origin"`
	Path   string `json:"path,omitempty"`
	// Entry is the entry's name, when the file had one.
	Entry string `json:"entry,omitempty"`
	// Pointer says where in the file (a JSON pointer into its YAML: "/egress/0"); empty for the file as a whole.
	Pointer string `json:"pointer,omitempty"`
	Reason  string `json:"reason"`
}
