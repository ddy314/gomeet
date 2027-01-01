//go:build !windows

package meeting

import ma "github.com/intermernet/gominiaudio"

func playOutput(id string, quit <-chan struct{}, write func([]byte)) error {
	stop, err := openDevice(ma.DeviceTypePlayback, id, ma.DeviceCallbacks{
		Data: func(_ *ma.Device, out, _ []byte, _ uint32) { write(out) },
	})
	if err != nil {
		return err
	}
	<-quit
	stop()
	return nil
}
