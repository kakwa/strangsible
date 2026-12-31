package api

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/labstack/echo/v5"
)

var apiValidator = newAPIValidator()

func newAPIValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(fld reflect.StructField) string {
		name := strings.SplitN(fld.Tag.Get("json"), ",", 2)[0]
		if name == "-" || name == "" {
			return fld.Name
		}
		return name
	})
	return v
}

// bindAndValidate binds the request body into dst and validates its struct tags,
// returning a probInvalidRequest problem on failure.
func bindAndValidate(c *echo.Context, dst any) error {
	if err := c.Bind(dst); err != nil {
		return probInvalidRequest.new(err)
	}
	if err := apiValidator.Struct(dst); err != nil {
		var errs validator.ValidationErrors
		if errors.As(err, &errs) && len(errs) > 0 {
			fe := errs[0]
			switch fe.Tag() {
			case "required":
				return probInvalidRequest.new(fmt.Sprintf("%s is required", fe.Field()))
			case "gte":
				return probInvalidRequest.new(fmt.Sprintf("%s must be >= %s", fe.Field(), fe.Param()))
			case "min":
				return probInvalidRequest.new(fmt.Sprintf("%s must have at least %s item(s)", fe.Field(), fe.Param()))
			default:
				return probInvalidRequest.new(fmt.Sprintf("%s failed validation %q", fe.Field(), fe.Tag()))
			}
		}
		return probInvalidRequest.new(err)
	}
	return nil
}
