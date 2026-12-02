package grpc

import (
	"errors"
	"time"

	"google.golang.org/grpc"
)

// OptionFunc configures the gRPC Component.
type OptionFunc func(*Component) error

// WithServerOptions applies grpc.ServerOption values to the server.
func WithServerOptions(options ...grpc.ServerOption) OptionFunc {
	return func(component *Component) error {
		if len(options) == 0 {
			return errors.New("no grpc options provided")
		}

		component.serverOptions = options
		return nil
	}
}

// WithReflection enables server reflection. Be cautious when exposing to the public internet.
func WithReflection() OptionFunc {
	return func(component *Component) error {
		component.enableReflection = true
		return nil
	}
}

// WithShutdownTimeout sets the maximum duration to wait for GracefulStop before falling back to Stop.
func WithShutdownTimeout(timeout time.Duration) OptionFunc {
	return func(component *Component) error {
		if timeout <= 0 {
			return errors.New("shutdown timeout should be a positive number")
		}

		component.shutdownTimeout = timeout
		return nil
	}
}
