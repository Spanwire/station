//go:build darwin && cgo

package approval

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework LocalAuthentication -framework Foundation
#import <LocalAuthentication/LocalAuthentication.h>
#include <stdlib.h>

// la_can is 1 when biometrics can be asked for now, else 0 and the LAError code in *code.
static int la_can(long *code) {
	LAContext *c = [LAContext new];
	NSError *e = nil;
	if ([c canEvaluatePolicy:LAPolicyDeviceOwnerAuthenticationWithBiometrics error:&e]) return 1;
	*code = e ? (long)e.code : 0;
	return 0;
}

static void *la_new(void) { return (__bridge_retained void *)[LAContext new]; }
static void la_free(void *c) { CFRelease(c); }
static void la_invalidate(void *c) { [(__bridge LAContext *)c invalidate]; }

// la_eval blocks until the person answers: 1 approved, 0 not, with the LAError code in *code.
static int la_eval(void *c, const char *reason, long *code) {
	dispatch_semaphore_t s = dispatch_semaphore_create(0);
	__block int ok = 0;
	__block long err = 0;
	[(__bridge LAContext *)c evaluatePolicy:LAPolicyDeviceOwnerAuthenticationWithBiometrics
	                        localizedReason:[NSString stringWithUTF8String:reason]
	                                  reply:^(BOOL success, NSError *e) {
		ok = success ? 1 : 0;
		err = e ? (long)e.code : 0;
		dispatch_semaphore_signal(s);
	}];
	dispatch_semaphore_wait(s, DISPATCH_TIME_FOREVER);
	*code = err;
	return ok;
}
*/
import "C"

import (
	"context"
	"fmt"
	"unsafe"
)

// LAError codes (LocalAuthentication/LAError.h) that mean nobody can answer, as opposed to a refusal.
var unavailableCodes = map[C.long]string{-5: "no passcode set", -6: "no Touch ID", -7: "no fingerprint enrolled", -8: "Touch ID locked out"}

// TouchIDAvailable reports whether this machine can ask for Touch ID now.
func TouchIDAvailable() bool {
	var code C.long
	return C.la_can(&code) == 1
}

func touchID(ctx context.Context, reason string) (bool, error) {
	var code C.long
	if C.la_can(&code) == 0 {
		return false, fmt.Errorf("%w: %s", ErrUnavailable, why(code))
	}
	c := C.la_new()
	defer C.la_free(c)
	invalidated := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		C.la_invalidate(c)
		close(invalidated)
	})
	cs := C.CString(reason)
	defer C.free(unsafe.Pointer(cs))
	ok := C.la_eval(c, cs, &code) == 1
	if !stop() {
		<-invalidated // la_invalidate runs on: the context is freed only after it
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !ok {
		if w, gone := unavailableCodes[code]; gone {
			return false, fmt.Errorf("%w: %s", ErrUnavailable, w)
		}
	}
	return ok, nil
}

func why(code C.long) string {
	if w, ok := unavailableCodes[code]; ok {
		return w
	}
	return fmt.Sprintf("Touch ID unavailable (%d)", code)
}
