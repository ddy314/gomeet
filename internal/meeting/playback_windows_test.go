//go:build windows

package meeting

import (
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
)

// Simulate both WASAPI interfaces without opening an audio device. The
// callbacks are registered once and each test supplies its own COM object.
type testOutput struct {
	outputCOM
	padding                  uint32
	nilBuffer                bool
	getResult, releaseResult uintptr
	data                     [16]byte
	calls                    string
}

var testOutputTable = [15]uintptr{
	6: windows.NewCallback(func(o *testOutput, padding *uint32) uintptr {
		*padding = o.padding
		return 0
	}),
	3: windows.NewCallback(func(o *testOutput, frames uintptr, data **byte) uintptr {
		o.calls += fmt.Sprintf("GetBuffer(%d)", frames)
		if o.getResult == 0 && !o.nilBuffer {
			*data = &o.data[0]
		}
		return o.getResult
	}),
	4: windows.NewCallback(func(o *testOutput, frames, flags uintptr) uintptr {
		o.calls += fmt.Sprintf(" ReleaseBuffer(%d, %d)", frames, flags)
		return o.releaseResult
	}),
}

func TestFillOutput(t *testing.T) {
	const failed = 0x80004005 // E_FAIL
	for _, tc := range []struct {
		name      string
		output    testOutput
		wantErr   bool
		wantCalls string
	}{
		{"nil buffer", testOutput{padding: 1, nilBuffer: true}, true, "GetBuffer(3) ReleaseBuffer(3, 2)"},
		{"available frames", testOutput{padding: 1}, false, "GetBuffer(3) write(12) ReleaseBuffer(3, 0)"},
		{"full", testOutput{padding: 4}, false, ""},
		{"excess padding", testOutput{padding: 5}, true, ""},
		{"get failed", testOutput{getResult: failed}, true, "GetBuffer(4)"},
		{"release failed", testOutput{releaseResult: failed}, true, "GetBuffer(4) write(16) ReleaseBuffer(4, 0)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &tc.output
			o.vtable = &testOutputTable
			err := fillOutput(&o.outputCOM, &o.outputCOM, 4, func(out []byte) {
				o.calls += fmt.Sprintf(" write(%d)", len(out))
				if len(out) == 0 || &out[0] != &o.data[0] {
					t.Error("write did not receive the WASAPI buffer")
				}
			})
			if (err != nil) != tc.wantErr || o.calls != tc.wantCalls {
				t.Fatalf("calls %q, error %v, want %q, want error %t", o.calls, err, tc.wantCalls, tc.wantErr)
			}
		})
	}
}
