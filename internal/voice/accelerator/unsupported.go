//go:build !amd64 || (!linux && !windows) || android

package accelerator

import "errors"

type Device struct{}

var errUnsupported = errors.New("OpenCL voice inference requires Linux or Windows on amd64")

func Open([]float32) (*Device, error)                         { return nil, errUnsupported }
func (*Device) Infer(*[2][256]float32, *[2][64]float32) error { return errUnsupported }
func (*Device) Close()                                        {}
