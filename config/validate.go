package cfg

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/robfig/cron/v3"
)

var cfgValidator = newConfigValidator()

func newConfigValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(fld reflect.StructField) string {
		name := strings.SplitN(fld.Tag.Get("yaml"), ",", 2)[0]
		if name == "-" || name == "" {
			return fld.Name
		}
		return name
	})
	_ = v.RegisterValidation("cron", func(fl validator.FieldLevel) bool {
		raw := strings.TrimSpace(fl.Field().String())
		if raw == "" {
			return true
		}
		parsed, err := cron.ParseStandard(raw)
		return err == nil && !parsed.Next(time.Now()).IsZero()
	})
	_ = v.RegisterValidation("httpurl", func(fl validator.FieldLevel) bool {
		raw := strings.TrimSpace(fl.Field().String())
		if raw == "" {
			return true
		}
		u, err := url.Parse(raw)
		return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
	})
	_ = v.RegisterValidation("aeskey", func(fl validator.FieldLevel) bool {
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(fl.Field().String()))
		return err == nil && (len(key) == 16 || len(key) == 24 || len(key) == 32)
	})
	return v
}

// validateStruct runs cfgValidator on s and formats the first validation error
// with prefix (e.g. "server") and the YAML field path.
func validateStruct(prefix string, s any) error {
	err := cfgValidator.Struct(s)
	if err == nil {
		return nil
	}
	var errs validator.ValidationErrors
	if !errors.As(err, &errs) || len(errs) == 0 {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	fe := errs[0]
	path := fe.Namespace()
	if idx := strings.IndexByte(path, '.'); idx >= 0 {
		path = path[idx+1:]
	}
	switch fe.Tag() {
	case "required":
		if path == "path" {
			return fmt.Errorf("%s needs a path", prefix)
		}
		return fmt.Errorf("%s: %s is required", prefix, path)
	case "required_if":
		if path == "tls.cert_file" || path == "tls.key_file" {
			return fmt.Errorf("%s: tls.cert_file and tls.key_file are required when tls.enabled is set", prefix)
		}
		return fmt.Errorf("%s: %s is required", prefix, path)
	case "gte":
		return fmt.Errorf("%s: %s must not be negative", prefix, path)
	case "oneof":
		return fmt.Errorf("%s: %s must be one of %s (got %q)", prefix, path, fe.Param(), fe.Value())
	case "httpurl":
		return fmt.Errorf("%s: %s %q must be an http(s) URL", prefix, path, fe.Value())
	case "cron":
		return fmt.Errorf("%s: %s: invalid schedule %q", prefix, path, fe.Value())
	case "base64":
		return fmt.Errorf("%s: %s is not valid base64", prefix, path)
	case "aeskey":
		return fmt.Errorf("%s: %s must decode to 16, 24 or 32 bytes (generate one with `openssl rand -base64 32`)", prefix, path)
	default:
		return fmt.Errorf("%s: %s failed validation %q", prefix, path, fe.Tag())
	}
}
