package client

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/moriyoshi/wei/api"
)

func pluginsPath(env string) string { return envPath(env) + "/plugins" }

func pluginPath(env, name string) string { return pluginsPath(env) + "/" + url.PathEscape(name) }

// Plugins lists the plugins that ship with the daemon, as the environment has them.
func (c *Client) Plugins(ctx context.Context, env string) ([]api.Plugin, error) {
	var out []api.Plugin
	err := c.do(ctx, "GET", pluginsPath(env), nil, &out)
	return out, err
}

// OnBuiltinPlugins is the names of the built-in plugins that are on in the environment, in the order the daemon lists them, at most
// api.MaxSuggestedPlugins: what a box made from the environment suggests unless a person says otherwise.
func (c *Client) OnBuiltinPlugins(ctx context.Context, env string) ([]string, error) {
	ps, err := c.Plugins(ctx, env)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ps {
		if p.Enabled && p.Source.Kind == api.PluginSourceBuiltin && len(out) < api.MaxSuggestedPlugins {
			out = append(out, p.Name)
		}
	}
	return out, nil
}

// Plugin reads one plugin as the environment has it.
func (c *Client) Plugin(ctx context.Context, env, name string) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "GET", pluginPath(env, name), nil, &out)
	return out, err
}

// SetPlugin enables or disables a plugin. Only a person does this; enabling says the hash of the manifest the person saw.
func (c *Client) SetPlugin(ctx context.Context, env, name string, req api.PluginSetRequest) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "PUT", pluginPath(env, name), req, &out)
	return out, err
}

// CallPlugin calls an endpoint of the plugin as the person. The answer is the plugin's, whatever its status.
func (c *Client) CallPlugin(ctx context.Context, env, name string, req api.PluginCallRequest) (api.PluginCallResult, error) {
	var out api.PluginCallResult
	err := c.do(ctx, "POST", pluginPath(env, name)+"/:call", req, &out)
	return out, err
}

// ShippedPlugins lists the plugins the daemon carries with the manifests a person reads, before any environment has them (a launch's plugins say the
// hash of one as `accept`).
func (c *Client) ShippedPlugins(ctx context.Context) ([]api.ShippedPlugin, error) {
	var out []api.ShippedPlugin
	err := c.do(ctx, "GET", "/plugins/shipped", nil, &out)
	return out, err
}

// PluginSkill is GET /plugins/{plugin}/skills/{skill}: one skill of a plugin with the text of its files. digest, when it is not empty, names the stored
// package to read it from (an update staged beside the one that runs).
func (c *Client) PluginSkill(ctx context.Context, plugin, skill, digest string) (api.PluginSkillText, error) {
	var out api.PluginSkillText
	path := "/plugins/" + url.PathEscape(plugin) + "/skills/" + url.PathEscape(skill)
	if digest != "" {
		path += "?package=" + url.QueryEscape(digest)
	}
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// PluginsOverview is GET /plugins: the enabled plugins of every environment.
func (c *Client) PluginsOverview(ctx context.Context) (api.PluginsOverview, error) {
	var out api.PluginsOverview
	err := c.do(ctx, "GET", "/plugins", nil, &out)
	return out, err
}

// DeclinePlugin answers a Vagrantfile's proposal of the plugin "no": it stays off and is not offered again while the Vagrantfile lists it. Only a
// person does this.
func (c *Client) DeclinePlugin(ctx context.Context, env, name string) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "POST", pluginPath(env, name)+"/:decline", nil, &out)
	return out, err
}

// ProbePlugin asks a running plugin for its health now and returns the plugin with what the probe found.
func (c *Client) ProbePlugin(ctx context.Context, env, name string) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "POST", pluginPath(env, name)+"/:probe", nil, &out)
	return out, err
}

// UpdatePlugin stages the package with that digest beside the one the plugin runs in the environment (req.Accept empty): the answer's `update` is the diff to
// review. With req.Accept set to the update's hash it makes the update the one that runs; the plugin's data stays. Only a person does this.
func (c *Client) UpdatePlugin(ctx context.Context, env, name string, req api.PluginUpdateRequest) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "POST", pluginPath(env, name)+"/:update", req, &out)
	return out, err
}

// DiscardPluginUpdate drops the update that is staged beside the plugin (the package stays installed).
func (c *Client) DiscardPluginUpdate(ctx context.Context, env, name string) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "POST", pluginPath(env, name)+"/:discard-update", nil, &out)
	return out, err
}

// RollbackPlugin goes back to the package the plugin ran before its last update, as it was accepted; the data is not rolled back.
func (c *Client) RollbackPlugin(ctx context.Context, env, name string) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "POST", pluginPath(env, name)+"/:rollback", nil, &out)
	return out, err
}

// SetPluginSettings sets the values of a third-party plugin's settings (they replace what was set; a setting that is not given is its default).
func (c *Client) SetPluginSettings(ctx context.Context, env, name string, config map[string]string) (api.Plugin, error) {
	var out api.Plugin
	err := c.do(ctx, "PUT", pluginPath(env, name)+"/settings", api.PluginSettingsRequest{Config: config}, &out)
	return out, err
}

// StagePluginPackage uploads a third-party plugin package (a `.weiplugin` file) and returns the review of it. sha256 is the digest the person
// expects ("" takes whatever the bytes hash to: for a tool that has just made the file); as is the local name ("" is the manifest's). created is
// false when the daemon had the same bytes already. Only a person does this.
func (c *Client) StagePluginPackage(ctx context.Context, body io.Reader, sha256, as string) (pkg api.PluginPackage, created bool, err error) {
	q := url.Values{}
	if sha256 != "" {
		q.Set("sha256", sha256)
	}
	if as != "" {
		q.Set("as", as)
	}
	path := "/plugin-packages"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	req, err := c.newRequest(ctx, http.MethodPost, path, body, "application/octet-stream")
	if err != nil {
		return pkg, false, err
	}
	status, err := c.sendStatus(req, &pkg)
	return pkg, status == http.StatusCreated, err
}

// PluginPackages lists the third-party packages the daemon has stored.
func (c *Client) PluginPackages(ctx context.Context) ([]api.PluginPackage, error) {
	var out []api.PluginPackage
	err := c.do(ctx, "GET", "/plugin-packages", nil, &out)
	return out, err
}

// PluginPackage reads one stored package by its digest.
func (c *Client) PluginPackage(ctx context.Context, digest string) (api.PluginPackage, error) {
	var out api.PluginPackage
	err := c.do(ctx, "GET", "/plugin-packages/"+url.PathEscape(digest), nil, &out)
	return out, err
}

// UninstallPluginPackage removes a stored package: refused (plugin_in_use) while any environment has the plugin on. deleteData also deletes the
// plugin's volumes in every environment.
func (c *Client) UninstallPluginPackage(ctx context.Context, digest string, deleteData bool) error {
	path := "/plugin-packages/" + url.PathEscape(digest)
	if deleteData {
		path += "?delete_data=true"
	}
	return c.do(ctx, "DELETE", path, nil, nil)
}

// PluginPolicy reads what the daemon's configuration allows for third-party plugins.
func (c *Client) PluginPolicy(ctx context.Context) (api.PluginPolicy, error) {
	var out api.PluginPolicy
	err := c.do(ctx, "GET", "/config/plugins", nil, &out)
	return out, err
}

// FetchPluginPackage has the daemon download a package from an address that plugins.third_party.url_allow lists, check it against sha256 (required)
// and stage it as an upload is staged. The daemon refuses an address that is not listed, one that resolves to a private address, and a file that
// does not hash to sha256, before it keeps anything. Only a person does this.
func (c *Client) FetchPluginPackage(ctx context.Context, req api.PluginFetchRequest) (pkg api.PluginPackage, created bool, err error) {
	data, err := json.Marshal(req)
	if err != nil {
		return pkg, false, err
	}
	hr, err := c.newRequest(ctx, http.MethodPost, "/plugin-packages/:fetch", bytes.NewReader(data), "application/json")
	if err != nil {
		return pkg, false, err
	}
	status, err := c.sendStatus(hr, &pkg)
	return pkg, status == http.StatusCreated, err
}

// PluginTrust lists the publishers' keys a person trusts.
func (c *Client) PluginTrust(ctx context.Context) ([]api.PluginTrustKey, error) {
	var out []api.PluginTrustKey
	err := c.do(ctx, "GET", "/plugin-trust", nil, &out)
	return out, err
}

// AddPluginTrust puts a publisher's key (one OpenSSH public key line) on the trust list. Only a person does this.
func (c *Client) AddPluginTrust(ctx context.Context, req api.PluginTrustRequest) (api.PluginTrustKey, error) {
	var out api.PluginTrustKey
	err := c.do(ctx, "POST", "/plugin-trust", req, &out)
	return out, err
}

// RemovePluginTrust takes a key off the trust list by its id. A plugin that runs from a package it signed stays on, and shows the signer as
// unlisted from then on.
func (c *Client) RemovePluginTrust(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/plugin-trust/"+url.PathEscape(id), nil, nil)
}
