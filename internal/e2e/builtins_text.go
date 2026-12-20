package e2e

import (
	"crypto/sha256"
	"encoding/hex"

	"go.starlark.net/starlark"
)

func textBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "sha256", Usage: "sha256(text)",
			Doc: "The SHA-256 of a text, as lower-case hex: for a name that changes when what it names does (a prepared image is named after the script that made it).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var text string
				if err := starlark.UnpackArgs("sha256", args, kwargs, "text", &text); err != nil {
					return nil, err
				}
				sum := sha256.Sum256([]byte(text))
				return starlark.String(hex.EncodeToString(sum[:])), nil
			}},
	}
}
