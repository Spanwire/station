package proc

import (
	"context"
	"os"
	"testing"

	"github.com/Spanwire/station/station/internal/run/runtest"
)

func TestList(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"ps -A -o pid= -o ppid=": {Out: "    1     0\n  100     1\n  200   100\n  300   200\n  400     1\n"}}}
	tab, err := List(context.Background(), fake)
	if err != nil {
		t.Fatal(err)
	}
	if !tab.Descends(300, 100) || !tab.Descends(100, 100) || tab.Descends(400, 100) || tab.Descends(999, 1) {
		t.Fatalf("descends wrong: %v", tab)
	}
	if !tab.HasChildren(200) || tab.HasChildren(300) {
		t.Fatal("children wrong")
	}
}

func TestDescends_Cycle(t *testing.T) {
	if (Table{1: 2, 2: 1}).Descends(1, 3) {
		t.Fatal("a cycle must end")
	}
}

func TestOS_AliveSelf(t *testing.T) {
	if !(OS{}).Alive(os.Getpid()) {
		t.Fatal("this process is alive")
	}
}
