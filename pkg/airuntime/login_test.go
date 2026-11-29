package airuntime

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexLoginStoresOnlyInConnectionHome(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node.js unavailable")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("Python unavailable")
	}
	bridge, err := filepath.Abs("../../integrations/ai-runtime/bridge.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(bridge), "node_modules")); err != nil {
		t.Skip("runtime packages not installed")
	}
	t.Setenv("N9E_AI_RUNTIME_BRIDGE", bridge)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	_ = os.MkdirAll(bin, 0700)
	script := `#!/usr/bin/env python3
import os,json,time,sys,datetime
if 'app-server' in sys.argv:
    cache=os.path.join(os.environ['CODEX_HOME'],'models_cache.json')
    assert not os.path.exists(cache), 'old account catalog must be invalidated'
    for line in sys.stdin:
        q=json.loads(line)
        if q.get('method')=='initialize':
            print(json.dumps({'id':q['id'],'result':{}}),flush=True)
        if q.get('method')=='model/list':
            with open(cache,'w') as f:json.dump({'fetched_at':datetime.datetime.now(datetime.timezone.utc).isoformat(),'models':[{'slug':'account-model','visibility':'list','display_name':'Account model'}]},f)
            print(json.dumps({'id':q['id'],'result':{'data':[]}}),flush=True)
    sys.exit(0)
print('https://auth.openai.com/codex/device\nEnter the one-time code:\nABCD-EFGHI',flush=True)
time.sleep(0.15)
with open(os.path.join(os.environ['CODEX_HOME'],'auth.json'),'w') as f:json.dump({'test':'private-fixture-secret'},f)
`
	if err = os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	s, _ := NewStore(filepath.Join(dir, "connections"))
	item, err := s.Create(Connection{Name: "test login", Adapter: "codex_local", Method: "subscription"})
	if err != nil {
		t.Fatal(err)
	}
	home, _ := s.Home(item.ID)
	if err = os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(`{"models":[{"slug":"old-account-model","visibility":"list"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartLogin(item.ID); err != nil {
		t.Fatal(err)
	}
	defer s.CancelLogin(item.ID)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		view, _ := s.LoginStatus(item.ID)
		if view.Status == "error" {
			t.Fatalf("login failed: %s", view.Error)
		}
		if view.Status == "signed_in" {
			if view.Error != "" {
				t.Fatalf("model discovery failed: %s", view.Error)
			}
			b, _ := json.Marshal(view)
			if strings.Contains(string(b), "private-fixture-secret") {
				t.Fatal("credential exposed in login response")
			}
			home, _ := s.Home(item.ID)
			if _, err = os.Stat(filepath.Join(home, "auth.json")); err != nil {
				t.Fatal(err)
			}
			catalog, err := s.Models(item.ID)
			if err != nil || len(catalog.Models) != 1 || catalog.Models[0].ID != "account-model" {
				t.Fatalf("fresh catalog unavailable after login: %+v, %v", catalog, err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("login never completed")
}
