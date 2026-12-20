package narrow

import (
	"errors"

	"github.com/moriyoshi/wei/internal/engine"
)

func asEngineError(err error, target **engine.Error) bool { return errors.As(err, target) }
