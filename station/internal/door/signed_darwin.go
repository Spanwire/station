//go:build darwin && cgo

package door

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <stdlib.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <bsm/libbsm.h>
#include <Security/Security.h>

// peer_valid checks the peer of the socket fd against the requirement req through its audit token, so a pid that
// is reused can't pass for the app: 0 when it meets it, -1 when the token can't be read, else the OSStatus.
static int peer_valid(int fd, const char *req) {
	audit_token_t token;
	socklen_t len = sizeof(token);
	if (getsockopt(fd, SOL_LOCAL, LOCAL_PEERTOKEN, &token, &len) != 0) {
		return -1;
	}
	CFDataRef data = CFDataCreate(NULL, (const UInt8 *)&token, sizeof(token));
	const void *keys[] = { kSecGuestAttributeAudit };
	const void *values[] = { data };
	CFDictionaryRef attrs = CFDictionaryCreate(NULL, keys, values, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	SecCodeRef code = NULL;
	OSStatus st = SecCodeCopyGuestWithAttributes(NULL, attrs, kSecCSDefaultFlags, &code);
	CFRelease(attrs);
	CFRelease(data);
	if (st != errSecSuccess) {
		return (int)st;
	}
	CFStringRef reqText = CFStringCreateWithCString(NULL, req, kCFStringEncodingUTF8);
	SecRequirementRef requirement = NULL;
	st = SecRequirementCreateWithString(reqText, kSecCSDefaultFlags, &requirement);
	CFRelease(reqText);
	if (st == errSecSuccess) {
		st = SecCodeCheckValidity(code, kSecCSDefaultFlags, requirement);
		CFRelease(requirement);
	}
	CFRelease(code);
	return (int)st;
}
*/
import "C"

import (
	"fmt"
	"net"
	"unsafe"
)

// Verify takes the peer's audit token from the socket and checks its code signature (ADR 0017).
func (s Signed) Verify(c *net.UnixConn) error {
	req, err := s.requirement()
	if err != nil {
		return err
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	creq := C.CString(req)
	defer C.free(unsafe.Pointer(creq))
	var st C.int
	if err := raw.Control(func(fd uintptr) { st = C.peer_valid(C.int(fd), creq) }); err != nil {
		return err
	}
	if st != 0 {
		return fmt.Errorf("%w (status %d)", ErrNotSigned, int(st))
	}
	return nil
}
