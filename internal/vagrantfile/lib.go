package vagrantfile

import (
	"embed"
	_ "embed"
	"strings"
	"sync"
)

// corelist.txt is what CRuby's core classes have (see scripts/ruby/corelist.sh):
// the built-in Ruby uses it to tell a method that only mruby lacks, for which
// another Ruby is the answer, from a mistake in the Vagrantfile.
//
//go:embed corelist.txt
var corelistTXT string

//go:embed rblib
var rblib embed.FS

var (
	coreOnce sync.Once
	coreSet  map[string]bool
)

func coreList() map[string]bool {
	coreOnce.Do(func() {
		coreSet = make(map[string]bool, 10000)
		for _, l := range strings.Split(corelistTXT, "\n") {
			if l != "" {
				coreSet[l] = true
			}
		}
	})
	return coreSet
}

// crubyHas says whether CRuby has a thing: kind "i" is an instance method
// (owner, name), "s" a singleton method, "c" a constant (name), "l" a library.
func crubyHas(kind, owner, name string) bool {
	set := coreList()
	switch kind {
	case "i":
		return set[owner+"#"+name]
	case "s":
		return set[owner+"."+name]
	case "c":
		return set["CONST "+owner]
	case "l":
		return set["LIB "+owner]
	}
	return false
}

// libAliases are libraries that are another one here.
var libAliases = map[string]string{
	"psych": "yaml", "json/ext": "json", "json/add/core": "json", "digest/md5": "digest", "digest/sha1": "digest",
	"digest/sha2": "digest", "digest/sha256": "digest", "ostruct.rb": "ostruct", "fileutils.rb": "fileutils",
	"tmpdir": "tempfile", "uri/generic": "uri", "uri/common": "uri", "io/wait": "ok", "etc.so": "etc",
}

// provided are the libraries that need nothing: the core of the built-in Ruby has them.
var provided = map[string]bool{
	"set": true, "rbconfig": true, "enumerator": true, "rational": true, "complex": true, "thread": true,
	"fiber": true, "continuation": false, "rubygems": true, "bundler": false, "ok": true, "monitor": false,
	"io/console": false, "English": true, "pp": true, "prettyprint": true, "objspace": false,
}

// opLib answers `require name` for a library of the standard library: ["src", source],
// ["ok"] (nothing to load), ["missing"] (Ruby has it, this one doesn't) or ["unknown"].
func opLib(b *builtinRun, a []any) (any, error) {
	name := argStr(a, 0)
	name = strings.TrimSuffix(name, ".rb")
	if al, ok := libAliases[name]; ok {
		name = al
	}
	if provided[name] {
		return []any{"ok"}, nil
	}
	if src, err := rblib.ReadFile("rblib/" + name + ".rb"); err == nil {
		return []any{"src", string(src), name}, nil
	}
	if crubyHas("l", name, "") || crubyHas("l", strings.SplitN(name, "/", 2)[0], "") {
		return []any{"missing"}, nil
	}
	return []any{"unknown"}, nil
}
