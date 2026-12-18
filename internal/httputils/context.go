package httputils

import "context"

type payloadLoggingKey struct{}

// WithPayloadLogging returns a context that carries the --insecure-log-http-payload flag value.
func WithPayloadLogging(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, payloadLoggingKey{}, enabled)
}

// PayloadLogging returns the --insecure-log-http-payload flag value from the context.
func PayloadLogging(ctx context.Context) bool {
	v, _ := ctx.Value(payloadLoggingKey{}).(bool)
	return v
}

type secretRequestBodyKey struct{}

// WithSecretRequestBody marks a request whose body carries secrets, such as a
// signing secret or a bearer token for another service. The
// --insecure-log-http-payload dump then shows its headers but not its body.
func WithSecretRequestBody(ctx context.Context) context.Context {
	return context.WithValue(ctx, secretRequestBodyKey{}, true)
}

func secretRequestBody(ctx context.Context) bool {
	v, _ := ctx.Value(secretRequestBodyKey{}).(bool)
	return v
}
