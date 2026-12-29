package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

type fakeCredentials struct {
	fakeDriven
	got []wire.CredentialArgs
	err error
}

func (f *fakeCredentials) Credential(a wire.CredentialArgs) error {
	f.got = append(f.got, a)
	return f.err
}

func TestCredentialGoesToTheDriver(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-credential.json", &cmd)
	fc := &fakeCredentials{}
	a := newActions(&runtest.Fake{})
	a.Driven = fc
	if r := a.Do(context.Background(), cmd); !r.OK || resultJSON(t, r) != `{"ok":true,"result":{}}` {
		t.Fatalf("%+v", r)
	}
	if len(fc.got) != 1 || fc.got[0].Repository == nil || fc.got[0].Repository.Path != "acme/widgets.git" {
		t.Fatalf("%+v", fc.got)
	}
	var forget wire.Command
	fixture(t, "command-credential-forget.json", &forget)
	if r := a.Do(context.Background(), forget); !r.OK || len(fc.got) != 2 || fc.got[1].Repository != nil {
		t.Fatalf("%+v %+v", r, fc.got)
	}
	// the driver's refusal is the answer, and it names no secret
	fc.err = errors.New("refused: Qwen Code sessions can't carry a repository token")
	r := a.Do(context.Background(), cmd)
	if r.OK || r.Error != fc.err.Error() || strings.Contains(resultJSON(t, r), "ghu_") {
		t.Fatalf("%+v", r)
	}
}

func TestCredentialRefusesWhatItDoesntKnow(t *testing.T) {
	a := newActions(&runtest.Fake{})
	cmd := wire.Command{ID: "1", Action: wire.ActionCredential, Args: json.RawMessage(`{"sessionId":"x","repository":null}`)}
	if r := a.Do(context.Background(), cmd); r.OK || !strings.Contains(r.Error, "no repository tokens") {
		t.Fatalf("without a driver: %+v", r)
	}
	fc := &fakeCredentials{}
	a.Driven = fc
	cmd.Args = json.RawMessage(`{"sessionId":"x","repository":null,"command":"git push"}`)
	if r := a.Do(context.Background(), cmd); r.OK || !strings.HasPrefix(r.Error, "refused:") || len(fc.got) != 0 {
		t.Fatalf("an unknown argument: %+v", r)
	}
	cmd.Args = json.RawMessage(`{"sessionId":"x","repository":{"host":"github.com","path":"a/b","username":"u","secret":"s","expiresAt":"2026-12-29T18:00:00Z","helper":"!sh"}}`)
	if r := a.Do(context.Background(), cmd); r.OK || len(fc.got) != 0 {
		t.Fatalf("an unknown field of the repository: %+v", r)
	}
}
