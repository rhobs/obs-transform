// Package processor defines the boundary between API handlers and transports.
package processor

import "context"

// Headers contains the request fields needed by API processors.
type Headers struct {
	Method, Path                 string
	ContentType, ContentEncoding string
	Buffered, EndOfStream        bool
}

// Result describes a request mutation or rejection.
type Result struct {
	Path      string
	Body      []byte
	Rejection *Rejection
}

type Rejection struct {
	StatusCode int
	Message    string
}

// Inputs contains trusted metadata and native properties fixed at headers time.
type Inputs struct {
	Attributes, JWT, Envoy map[string]any
	JWTError               error
}

func (i *Inputs) Attribute(name string) (string, bool) {
	if i == nil {
		return "", false
	}
	value, ok := i.Attributes[name].(string)
	return value, ok
}

func Reject(code int, message string) Result {
	return Result{Rejection: &Rejection{StatusCode: code, Message: message}}
}

// Processor returns a nil request when its API, method, or path does not match.
type Processor interface {
	ProcessHeaders(context.Context, Headers, *Inputs) (Request, Result)
}

// Request holds the API's state for processing subsequent request bodies.
type Request interface {
	ProcessBody(context.Context, []byte) Result
}
