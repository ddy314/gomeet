//go:build !amd64 || (!linux && !windows) || android

package accelerator

import "errors"

type Device struct{}

var errUnsupported = errors.New("OpenCL voice inference requires Linux or Windows on amd64")

func Open([]float32) (*Device, error)                                { return nil, errUnsupported }
func (*Device) Infer(*[2][640]float32, *[2][128]float32, bool) error { return errUnsupported }
func (*Device) Close()                                               {}

type SSMDevice struct{}

func OpenSSM([]float32) (*SSMDevice, error)                   { return nil, errUnsupported }
func (*SSMDevice) Reset(*[1024]float32, *[2048]float32) error { return errUnsupported }
func (*SSMDevice) Infer(*[2][768]float32, *[2][128]float32, *[1024]float32) error {
	return errUnsupported
}
func (*SSMDevice) Close() {}
