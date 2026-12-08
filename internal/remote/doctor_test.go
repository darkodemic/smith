package remote

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
)

// fakeDaemonSSH answers system.ping and access.describe like smithd behind the
// relay would, so the doctor can be exercised without a network.
func fakeDaemonSSH(t *testing.T, dir, role, hostUUID, endpointHost string) string {
	t.Helper()
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\"\\([^\"]*\\)\".*/\\1/p')\n" +
		"  case \"$line\" in\n" +
		"    *\\\"method\\\":\\\"" + controlapi.MethodPing + "\\\"*) printf '{\"id\":\"%s\",\"type\":\"result\",\"result\":{\"version\":\"1.2.3\",\"protocol\":" + itoa(control.ProtocolVersion) + ",\"daemon_uid\":1001,\"time\":\"2026-09-06T10:00:00Z\",\"role\":\"" + role + "\"}}\\n' \"$id\" ;;\n" +
		"    *\\\"method\\\":\\\"" + controlapi.MethodAccessDescribe + "\\\"*) printf '{\"id\":\"%s\",\"type\":\"result\",\"result\":{\"host_uuid\":\"" + hostUUID + "\",\"gateway_account\":\"smith-gateway\",\"generation\":3,\"sandboxes\":[{\"name\":\"demo\",\"sandbox_id\":\"11111111-1111-4111-8111-111111111111\",\"endpoint_host\":\"" + endpointHost + "\",\"endpoint_port\":22101}]}}\\n' \"$id\" ;;\n" +
		"    *) printf '{\"id\":\"%s\",\"type\":\"error\",\"error\":{\"category\":\"unsupported\",\"message\":\"no\"}}\\n' \"$id\" ;;\n" +
		"  esac\n" +
		"done\n"
	p := filepath.Join(dir, "ssh-"+role)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func itoa(n int) string { return strconv.Itoa(n) }

func statusOf(rep Report, id string) (string, string) {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c.Status, c.Detail
		}
	}
	return "", ""
}

func TestRemoteDoctorHealthyChannel(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "id")
	if err := os.WriteFile(identity, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	kh := filepath.Join(dir, "kh")
	if err := os.WriteFile(kh, []byte("[ws.example]:2222 ssh-ed25519 AAAA host\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uuid := "77777777-7777-4777-8777-777777777777"
	r := Remote{GatewayHost: "ws.example", GatewayPort: 2222, OperatorUser: "smith-operator", OperatorIdentity: identity, KnownHostsFile: kh, HostUUID: uuid}
	rep := Doctor(t.Context(), DoctorInputs{Name: "home", Remote: r, ClientVersion: "1.2.3",
		Transport: Transport{SSHPath: fakeDaemonSSH(t, dir, "remote_operator", uuid, "127.0.0.1")}})
	if rep.Failed() {
		t.Fatalf("healthy channel must not fail: %+v", rep.Checks)
	}
	for _, id := range []string{"registry", "identity", "known-hosts", "transport", "protocol", "version", "role", "endpoints", "host-uuid"} {
		if st, detail := statusOf(rep, id); st != StatusPass {
			t.Errorf("%s = %s (%s)", id, st, detail)
		}
	}
}

func TestRemoteDoctorTellsFailuresApart(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "id")
	if err := os.WriteFile(identity, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	kh := filepath.Join(dir, "kh")
	if err := os.WriteFile(kh, []byte("other.example ssh-ed25519 AAAA host\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Remote{GatewayHost: "ws.example", OperatorUser: "smith-operator", OperatorIdentity: identity, KnownHostsFile: kh}

	// Development role, unpinned host uuid, non-loopback endpoint.
	rep := Doctor(t.Context(), DoctorInputs{Name: "home", Remote: r, Transport: Transport{SSHPath: fakeDaemonSSH(t, dir, "operator", "88888888-8888-4888-8888-888888888888", "10.0.0.5")}})
	if st, _ := statusOf(rep, "identity"); st != StatusWarn {
		t.Errorf("loose identity mode must warn: %s", st)
	}
	if st, _ := statusOf(rep, "known-hosts"); st != StatusFail {
		t.Errorf("missing gateway entry must fail: %s", st)
	}
	if st, _ := statusOf(rep, "role"); st != StatusWarn {
		t.Errorf("local operator role over the channel must warn: %s\n%+v", st, rep.Checks)
	}
	if st, detail := statusOf(rep, "endpoints"); st != StatusFail || !strings.Contains(detail, "10.0.0.5") {
		t.Errorf("non-loopback endpoint must fail: %s %s", st, detail)
	}
	if st, _ := statusOf(rep, "host-uuid"); st != StatusWarn {
		t.Errorf("unpinned host uuid must warn: %s", st)
	}

	// Pinned uuid that no longer matches is a hard failure.
	r.HostUUID = "99999999-9999-4999-8999-999999999999"
	rep = Doctor(t.Context(), DoctorInputs{Name: "home", Remote: r, Transport: Transport{SSHPath: fakeDaemonSSH(t, dir, "remote_operator", "88888888-8888-4888-8888-888888888888", "127.0.0.1")}})
	if st, _ := statusOf(rep, "host-uuid"); st != StatusFail {
		t.Errorf("uuid mismatch must fail: %s", st)
	}

	// Transport failures keep their classification.
	failing := filepath.Join(dir, "ssh-refused")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\necho 'smith-control-stdio: this account accepts only the \"smith-rpc\" request' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rep = Doctor(t.Context(), DoctorInputs{Name: "home", Remote: r, Transport: Transport{SSHPath: failing}})
	if st, detail := statusOf(rep, "transport"); st != StatusFail || !strings.Contains(detail, "refused the remote control request") {
		t.Errorf("refused channel = %s %s", st, detail)
	}
	if !rep.Failed() {
		t.Fatal("report must fail")
	}
	if _, ok := statusOf(rep, "role"); ok != "" {
		t.Fatal("no daemon checks after a transport failure")
	}
}

func TestHasKnownHost(t *testing.T) {
	data := "# comment\nws.example,10.0.0.1 ssh-ed25519 AAAA\n[ws2.example]:2222 ssh-ed25519 BBBB\n"
	cases := map[[2]string]bool{{"ws.example", "22"}: true, {"ws2.example", "2222"}: true, {"ws2.example", "22"}: false, {"nope", "22"}: false}
	for k, want := range cases {
		port := 22
		if k[1] == "2222" {
			port = 2222
		}
		if got := hasKnownHost(data, k[0], port); got != want {
			t.Errorf("%v = %v", k, got)
		}
	}
}
