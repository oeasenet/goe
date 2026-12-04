package http

import (
	"regexp"
	"strconv"
	"uuid"

	"github.com/gofiber/fiber/v3"
)

var (
	slugRegex  = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	emailRegex = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)
)

// Custom route constraints for GoFiber v3
// These constraints can be used in route definitions like:
//   app.Get("/users/:id<uuid>", handler)
//   app.Get("/posts/:page<uint>", handler)
//
// Fiber v3.4 unified built-in and custom constraints behind fiber.ConstraintHandler,
// but app.RegisterCustomConstraint still takes the fiber.CustomConstraint interface
// (Name + Execute), which Fiber wraps internally. Each constraint below implements
// that interface directly rather than embedding it, so the compiler — not a nil
// interface at request time — enforces the contract if Fiber's signature ever changes.

var (
	_ fiber.CustomConstraint = (*UUIDConstraint)(nil)
	_ fiber.CustomConstraint = (*UIntConstraint)(nil)
	_ fiber.CustomConstraint = (*SlugConstraint)(nil)
	_ fiber.CustomConstraint = (*EmailConstraint)(nil)
)

// UUIDConstraint validates that a route parameter is a valid UUID
type UUIDConstraint struct{}

// Name returns the constraint name for use in route definitions
func (*UUIDConstraint) Name() string {
	return "uuid"
}

// Execute validates the parameter value
func (*UUIDConstraint) Execute(param string, args ...string) bool {
	_, err := uuid.Parse(param)
	return err == nil
}

// UIntConstraint validates that a route parameter is a positive integer: an
// identifier or a page number. Zero does not match.
type UIntConstraint struct{}

// Name returns the constraint name for use in route definitions
func (*UIntConstraint) Name() string {
	return "uint"
}

// Execute validates the parameter value
func (*UIntConstraint) Execute(param string, args ...string) bool {
	val, err := strconv.ParseUint(param, 10, 64)
	if err != nil {
		return false
	}
	return val > 0
}

// SlugConstraint validates that a route parameter is a valid URL slug
// (lowercase alphanumeric with hyphens)
type SlugConstraint struct{}

// Name returns the constraint name for use in route definitions
func (*SlugConstraint) Name() string {
	return "slug"
}

// Execute validates the parameter value
func (*SlugConstraint) Execute(param string, args ...string) bool {
	if param == "" {
		return false
	}
	return slugRegex.MatchString(param)
}

// EmailConstraint validates that a route parameter looks like an email
type EmailConstraint struct{}

// Name returns the constraint name for use in route definitions
func (*EmailConstraint) Name() string {
	return "email"
}

// Execute validates the parameter value
func (*EmailConstraint) Execute(param string, args ...string) bool {
	if param == "" {
		return false
	}
	return emailRegex.MatchString(param)
}

// RegisterDefaultConstraints registers all default GOE constraints with the Fiber app
// Call this in your application setup to enable constraint-based route validation:
//
//	app := kernel.App()
//	http.RegisterDefaultConstraints(app)
//	app.Get("/users/:id<uuid>", handler)
//	app.Get("/posts/:page<uint>", handler)
//	app.Get("/articles/:slug<slug>", handler)
func RegisterDefaultConstraints(app *fiber.App) {
	app.RegisterCustomConstraint(&UUIDConstraint{})
	app.RegisterCustomConstraint(&UIntConstraint{})
	app.RegisterCustomConstraint(&SlugConstraint{})
	app.RegisterCustomConstraint(&EmailConstraint{})
}
