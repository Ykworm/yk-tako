package runengine

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type flowNetworkTestCommand struct {
	executable string
	args       []string
	stdin      string
}

type flowNetworkTestListener struct {
	net.Listener
	address *net.TCPAddr
}

func (l *flowNetworkTestListener) Addr() net.Addr { return l.address }

type flowNetworkTestRunner struct {
	mu       sync.Mutex
	commands []flowNetworkTestCommand
	fail     func(flowNetworkTestCommand) error
}

func (r *flowNetworkTestRunner) Run(_ context.Context, path string, args []string, stdin io.Reader) ([]byte, error) {
	input := ""
	if stdin != nil {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, err
		}
		input = string(data)
	}
	command := flowNetworkTestCommand{executable: path, args: append([]string(nil), args...), stdin: input}
	r.mu.Lock()
	r.commands = append(r.commands, command)
	r.mu.Unlock()
	if r.fail != nil {
		if err := r.fail(command); err != nil {
			return []byte("private command output"), err
		}
	}
	return nil, nil
}

func (r *flowNetworkTestRunner) snapshot() []flowNetworkTestCommand {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]flowNetworkTestCommand(nil), r.commands...)
}

type flowNetworkTestLeases struct {
	mu          sync.Mutex
	active      map[string]string
	released    map[string]string
	allocateErr error
	releaseErr  error
}

func newFlowNetworkTestLeases() *flowNetworkTestLeases {
	return &flowNetworkTestLeases{active: make(map[string]string), released: make(map[string]string)}
}

func (s *flowNetworkTestLeases) AllocateFlowNetworkLease(_ context.Context, callID, prefix string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.allocateErr != nil {
		return "", s.allocateErr
	}
	parsed, err := netip.ParsePrefix(prefix)
	if err != nil || callID == "" {
		return "", errors.New("invalid lease request")
	}
	for i := 0; i < 64; i++ {
		address := parsed.Masked().Addr()
		for j := 0; j < i; j++ {
			address = address.Next().Next().Next().Next()
		}
		candidate := netip.PrefixFrom(address, 30).String()
		used := false
		for _, subnet := range s.active {
			used = used || subnet == candidate
		}
		if !used {
			s.active[callID] = candidate
			return candidate, nil
		}
	}
	return "", errors.New("no subnet")
}

func (s *flowNetworkTestLeases) ReleaseFlowNetworkLease(_ context.Context, callID, subnet string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.releaseErr != nil {
		err := s.releaseErr
		s.releaseErr = nil
		return err
	}
	if s.active[callID] != subnet {
		return errors.New("lease identity mismatch")
	}
	delete(s.active, callID)
	s.released[callID] = subnet
	return nil
}

func (s *flowNetworkTestLeases) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active), len(s.released)
}

func flowNetworkTestExecution() FlowDriverExecution {
	return FlowDriverExecution{
		ID: "fe_network_test", FlowID: "fl_network_test", TenantID: "t_network_test",
		AttemptID: "fe_network_test", DriverLeaseEpoch: 1,
	}
}

func flowNetworkTestSpec() FlowProcessSpec {
	return FlowProcessSpec{
		ExecutionID: "fe_network_test", CallID: "fc_network_test", AgentName: "researcher",
		Env: map[string]string{
			"TAKO_FLOW_CALL_ID":       "fc_network_test",
			"TAKO_FLOW_EXECUTION_ID":  "fe_network_test",
			"TAKO_FLOW_BOOTSTRAP_DSN": "postgres://fc_network_test:p%40ss%3Aword@127.0.0.1:5432/flow_test?sslmode=disable&application_name=flow-agent",
		},
	}
}

func flowNetworkTestProvider(t *testing.T, platform string, runner *flowNetworkTestRunner, leases *flowNetworkTestLeases) *flowNetworkProvider {
	t.Helper()
	provider, err := newFlowNetworkProvider(FlowNetworkOptions{
		Platform: platform, NetNSPrefix: "10.253.0.0/16", Leases: leases, Runner: runner,
		Executables: map[string]string{"ip": "/test/ip", "nft": "/test/nft", "sysctl": "/test/sysctl"},
		Listen: func(network, address string) (net.Listener, error) {
			if network != flowRelayNetwork(platform) {
				t.Fatalf("listener network = %q", network)
			}
			if platform == "linux" {
				// Linux command construction is tested on macOS without claiming a
				// real namespace. Only the listener socket is local loopback.
				listener, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					return nil, err
				}
				return &flowNetworkTestListener{Listener: listener, address: &net.TCPAddr{IP: net.ParseIP("10.253.0.1"), Port: listener.Addr().(*net.TCPAddr).Port}}, nil
			}
			return net.Listen(network, address)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestFlowNetworkProviderRejectsUnsafeConfiguration(t *testing.T) {
	for _, test := range []struct {
		name    string
		options FlowNetworkOptions
	}{
		{"missing leases", FlowNetworkOptions{Platform: "darwin"}},
		{"unsupported platform", FlowNetworkOptions{Platform: "windows", Leases: newFlowNetworkTestLeases()}},
		{"non IPv4 prefix", FlowNetworkOptions{Platform: "darwin", Leases: newFlowNetworkTestLeases(), NetNSPrefix: "fd00::/64"}},
		{"narrow prefix", FlowNetworkOptions{Platform: "darwin", Leases: newFlowNetworkTestLeases(), NetNSPrefix: "10.0.0.0/29"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewFlowNetworkProvider(test.options); err == nil {
				t.Fatal("expected configuration rejection")
			}
		})
	}
	if _, err := NewFlowNetworkProviderForStore(nil, FlowNetworkOptions{}); err == nil {
		t.Fatal("nil store must not select a process-local allocator")
	}
}

func TestFlowNetworkRelayDSNPreservesCredentialsAndRewritesEndpoint(t *testing.T) {
	provider, err := newFlowNetworkProvider(FlowNetworkOptions{
		Platform: "darwin", Leases: newFlowNetworkTestLeases(),
		LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	original := "postgres://fc_test:p%40ss%3Aword@localhost:5544/flow_test?sslmode=require&application_name=agent"
	config, err := pgx.ParseConfig(original)
	if err != nil {
		t.Fatal(err)
	}
	target, err := provider.localPGAddress(context.Background(), config)
	if err != nil || target != "127.0.0.1:5544" {
		t.Fatalf("target = %q, err = %v", target, err)
	}
	relayDSN, err := flowRelayPGDSN(original, "127.0.0.1", 43123)
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := pgx.ParseConfig(relayDSN)
	if err != nil {
		t.Fatal(err)
	}
	if rewritten.Host != "127.0.0.1" || rewritten.Port != 43123 || rewritten.User != "fc_test" || rewritten.Password != "p@ss:word" || rewritten.Database != "flow_test" || rewritten.RuntimeParams["application_name"] != "agent" {
		t.Fatalf("relay DSN changed birth credentials or parameters: %#v", rewritten)
	}
	if rewritten.TLSConfig == nil || rewritten.TLSConfig.InsecureSkipVerify != config.TLSConfig.InsecureSkipVerify {
		t.Fatal("TLS mode was not preserved for the relay endpoint")
	}
}

func TestFlowNetworkProviderRejectsNonLocalPostgreSQL(t *testing.T) {
	provider := flowNetworkTestProvider(t, "darwin", &flowNetworkTestRunner{}, newFlowNetworkTestLeases())
	spec := flowNetworkTestSpec()
	spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"] = "postgres://fc_test:secret@192.0.2.10:5432/flow_test?sslmode=disable"
	if _, err := provider.PrepareCall(context.Background(), flowNetworkTestExecution(), spec); err == nil {
		t.Fatal("non-loopback PostgreSQL must be rejected before allocating resources")
	}
	active, _ := provider.leases.(*flowNetworkTestLeases).counts()
	if active != 0 {
		t.Fatal("rejected target consumed a lease")
	}
	t.Run("mixed DNS answers", func(t *testing.T) {
		leases := newFlowNetworkTestLeases()
		provider, err := newFlowNetworkProvider(FlowNetworkOptions{
			Platform: "darwin", Leases: leases,
			LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("192.0.2.10")}}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.PrepareCall(context.Background(), flowNetworkTestExecution(), flowNetworkTestSpec()); err == nil {
			t.Fatal("a non-loopback answer must fail closed even when an IPv4 loopback answer is also present")
		}
		active, _ := leases.counts()
		if active != 0 {
			t.Fatal("mixed DNS answers consumed a lease")
		}
	})
}

func TestFlowNetworkLinuxCallBuildsIsolationAndReleases(t *testing.T) {
	runner := &flowNetworkTestRunner{}
	leases := newFlowNetworkTestLeases()
	provider := flowNetworkTestProvider(t, "linux", runner, leases)
	execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
	network, err := provider.PrepareCall(context.Background(), execution, spec)
	if err != nil {
		t.Fatal(err)
	}
	if network.Namespace != "tfn"+flowNetworkHash(spec.CallID)[:8] || network.Subnet != "10.253.0.0/30" || network.RelayHost != "10.253.0.1" || network.RelayPort == 0 {
		t.Fatalf("unexpected network: %#v", network)
	}
	config, err := pgx.ParseConfig(spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"])
	if err != nil || config.Host != network.RelayHost || config.Port != uint16(network.RelayPort) || config.User != "fc_network_test" || config.Password != "p@ss:word" {
		t.Fatalf("birth DSN was not routed through relay: %#v, %v", config, err)
	}
	commands := runner.snapshot()
	if len(commands) != 12 {
		t.Fatalf("setup command count = %d, want 12: %#v", len(commands), commands)
	}
	if !reflect.DeepEqual(commands[0].args, []string{"netns", "add", network.Namespace}) ||
		!reflect.DeepEqual(commands[1].args, []string{"link", "add", "tf" + flowNetworkHash(spec.CallID)[:8], "type", "veth", "peer", "name", "tp" + flowNetworkHash(spec.CallID)[:8]}) {
		t.Fatalf("unexpected namespace/Veth commands: %#v", commands[:2])
	}
	rules := commands[11].stdin
	for _, required := range []string{"policy drop", "ip daddr 10.253.0.1 tcp dport " + strconvItoa(network.RelayPort) + " accept", "oifname \"lo\" accept", "meta l4proto arp accept", "ct state established,related accept"} {
		if !strings.Contains(rules, required) {
			t.Fatalf("nft rules missing %q:\n%s", required, rules)
		}
	}
	if strings.Contains(rules, "192.0.2.1") {
		t.Fatalf("nft rules contain a public address:\n%s", rules)
	}
	for _, line := range strings.Split(rules, "\n") {
		if strings.TrimSpace(line) == "accept" {
			t.Fatalf("nft rules contain an unrestricted accept:\n%s", rules)
		}
	}
	for _, command := range commands {
		joined := strings.Join(command.args, " ")
		if strings.Contains(joined, "route add") || strings.Contains(joined, "forward=1") || strings.Contains(joined, "nat") {
			t.Fatalf("unexpected routing/NAT command: %v", command.args)
		}
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
		t.Fatal(err)
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
		t.Fatalf("release must be idempotent: %v", err)
	}
	commands = runner.snapshot()
	last := commands[len(commands)-3:]
	if !strings.Contains(strings.Join(last[0].args, " "), "/test/nft delete table inet tako_") || last[1].args[0] != "link" || last[1].args[1] != "delete" || last[2].args[0] != "netns" || last[2].args[1] != "delete" {
		t.Fatalf("unexpected cleanup order: %#v", last)
	}
	active, released := leases.counts()
	if active != 0 || released != 1 {
		t.Fatalf("lease counts = active %d, released %d", active, released)
	}
}

func TestFlowNetworkLinuxSetupFailureCleansEveryCreatedResource(t *testing.T) {
	for _, failure := range []string{"link add", "link set tp", "addr add", "link set tf", "link set lo", "sysctl", "nft -f"} {
		t.Run(failure, func(t *testing.T) {
			runner := &flowNetworkTestRunner{fail: func(command flowNetworkTestCommand) error {
				if strings.Contains(strings.Join(command.args, " "), failure) {
					return errors.New("injected setup failure")
				}
				return nil
			}}
			leases := newFlowNetworkTestLeases()
			provider := flowNetworkTestProvider(t, "linux", runner, leases)
			execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
			originalDSN := spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"]
			if _, err := provider.PrepareCall(context.Background(), execution, spec); err == nil {
				t.Fatal("expected setup failure")
			}
			if spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"] != originalDSN {
				t.Fatal("failed preparation exposed a relay DSN")
			}
			commands := runner.snapshot()
			joined := make([]string, len(commands))
			for i, command := range commands {
				joined[i] = strings.Join(command.args, " ")
			}
			text := strings.Join(joined, "\n")
			if !strings.Contains(text, "netns delete tfn") || (failure != "link add" && !strings.Contains(text, "link delete tf")) {
				t.Fatalf("created resources were not deleted: %#v", commands)
			}
			if failure == "nft -f" && !strings.Contains(text, "delete table inet tako_") {
				t.Fatalf("partially installed nft table was not deleted: %#v", commands)
			}
			active, released := leases.counts()
			if active != 0 || released != 1 {
				t.Fatalf("failed setup leaked lease: active=%d released=%d", active, released)
			}
		})
	}
}

func TestFlowNetworkHostSetupFailureCleansNamespace(t *testing.T) {
	runner := &flowNetworkTestRunner{fail: func(command flowNetworkTestCommand) error {
		if strings.Contains(strings.Join(command.args, " "), "link set lo up") {
			return errors.New("injected loopback failure")
		}
		return nil
	}}
	provider := flowNetworkTestProvider(t, "linux", runner, newFlowNetworkTestLeases())
	if _, err := provider.PrepareHost(context.Background(), flowNetworkTestExecution()); err == nil {
		t.Fatal("expected host setup failure")
	}
	commands := runner.snapshot()
	if len(commands) != 3 || !reflect.DeepEqual(commands[2].args, []string{"netns", "delete", "tfn" + flowNetworkHash(flowNetworkTestExecution().ID)[:8]}) {
		t.Fatalf("host namespace was not cleaned: %#v", commands)
	}
}

func TestFlowNetworkPreparationFailuresDoNotFallback(t *testing.T) {
	t.Run("DSN form", func(t *testing.T) {
		runner := &flowNetworkTestRunner{}
		leases := newFlowNetworkTestLeases()
		provider := flowNetworkTestProvider(t, "linux", runner, leases)
		spec := flowNetworkTestSpec()
		spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"] = "host=127.0.0.1 port=5432 user=fc_network_test dbname=flow_test"
		if _, err := provider.PrepareCall(context.Background(), flowNetworkTestExecution(), spec); err == nil {
			t.Fatal("keyword DSN must be rejected instead of exposing credentials through URL rewriting")
		}
		if len(runner.snapshot()) != 0 {
			t.Fatal("resources created before DSN validation")
		}
		active, _ := leases.counts()
		if active != 0 {
			t.Fatal("rejected DSN consumed a lease")
		}
	})
	t.Run("lease", func(t *testing.T) {
		runner := &flowNetworkTestRunner{}
		leases := newFlowNetworkTestLeases()
		leases.allocateErr = errors.New("database unavailable")
		provider := flowNetworkTestProvider(t, "linux", runner, leases)
		if _, err := provider.PrepareCall(context.Background(), flowNetworkTestExecution(), flowNetworkTestSpec()); err == nil {
			t.Fatal("expected lease failure")
		}
		if len(runner.snapshot()) != 0 {
			t.Fatal("resources created before durable lease")
		}
	})
	t.Run("listener", func(t *testing.T) {
		runner := &flowNetworkTestRunner{}
		leases := newFlowNetworkTestLeases()
		provider, err := newFlowNetworkProvider(FlowNetworkOptions{
			Platform: "linux", Leases: leases, Runner: runner,
			Executables: map[string]string{"ip": "/test/ip", "nft": "/test/nft", "sysctl": "/test/sysctl"},
			Listen:      func(string, string) (net.Listener, error) { return nil, errors.New("address unavailable") },
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.PrepareCall(context.Background(), flowNetworkTestExecution(), flowNetworkTestSpec()); err == nil {
			t.Fatal("expected listener failure")
		}
		text := strings.Join(flowNetworkCommandText(runner.snapshot()), "\n")
		if !strings.Contains(text, "link delete") || !strings.Contains(text, "netns delete") {
			t.Fatalf("listener failure did not clean network: %s", text)
		}
		active, released := leases.counts()
		if active != 0 || released != 1 {
			t.Fatal("listener failure leaked lease")
		}
	})
}

func TestFlowNetworkHostLinuxIsLoopbackOnly(t *testing.T) {
	runner := &flowNetworkTestRunner{}
	provider := flowNetworkTestProvider(t, "linux", runner, newFlowNetworkTestLeases())
	execution := flowNetworkTestExecution()
	network, err := provider.PrepareHost(context.Background(), execution)
	if err != nil {
		t.Fatal(err)
	}
	if network.RelayHost != "" || network.RelayPort != 0 || network.Subnet != "" {
		t.Fatalf("host unexpectedly received call networking: %#v", network)
	}
	commands := runner.snapshot()
	if len(commands) != 2 || commands[0].args[0] != "netns" || commands[0].args[1] != "add" || !strings.Contains(strings.Join(commands[1].args, " "), "link set lo up") {
		t.Fatalf("unexpected host setup: %#v", commands)
	}
	if strings.Contains(strings.Join(flowNetworkCommandText(commands), " "), "veth") {
		t.Fatal("host namespace must not have a Veth")
	}
	if err := provider.ReleaseHost(context.Background(), execution, network); err != nil {
		t.Fatal(err)
	}
	if err := provider.ReleaseHost(context.Background(), execution, network); err != nil {
		t.Fatal(err)
	}
}

func TestFlowNetworkDarwinRelayForwardsTCPAndSeatbeltAllowsOnePort(t *testing.T) {
	backend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	backendDone := make(chan struct{})
	go func() {
		defer close(backendDone)
		conn, err := backend.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	leases := newFlowNetworkTestLeases()
	provider := flowNetworkTestProvider(t, "darwin", &flowNetworkTestRunner{}, leases)
	execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
	spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"] = "postgres://fc_test:secret@" + backend.Addr().String() + "/flow_test?sslmode=disable"
	network, err := provider.PrepareCall(context.Background(), execution, spec)
	if err != nil {
		t.Fatal(err)
	}
	if network.Namespace != "" || network.RelayHost != "127.0.0.1" || network.RelayPort == 0 {
		t.Fatalf("unexpected macOS network: %#v", network)
	}
	client, err := net.DialTimeout("tcp", net.JoinHostPort(network.RelayHost, strconvItoa(network.RelayPort)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, "postgres-bytes\n"); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	buffer := make([]byte, len("postgres-bytes\n"))
	if _, err := io.ReadFull(client, buffer); err != nil || string(buffer) != "postgres-bytes\n" {
		t.Fatalf("relay bytes = %q, err = %v", buffer, err)
	}
	_ = client.Close()
	profile, err := darwinFlowProfile(flowLauncherConfig{Kind: "call", AgentPath: "/test/agent", RelayHost: network.RelayHost, RelayPort: network.RelayPort})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(profile, "(deny default)") || strings.Count(profile, "(allow network-outbound") != 1 || !strings.Contains(profile, `(remote ip "localhost:`+strconvItoa(network.RelayPort)+`")`) {
		t.Fatalf("seatbelt profile is not single-port deny-default:\n%s", profile)
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort(network.RelayHost, strconvItoa(network.RelayPort)), 100*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("relay listener survived release")
	}
	<-backendDone
}

func TestFlowNetworkRelayForwardsConnectionLimitRejection(t *testing.T) {
	backend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var backendDone sync.WaitGroup
	backendDone.Add(4)
	for range 4 {
		go func() {
			defer backendDone.Done()
			conn, err := backend.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}()
	}
	t.Cleanup(func() {
		_ = backend.Close()
		backendDone.Wait()
	})
	provider := flowNetworkTestProvider(t, "darwin", &flowNetworkTestRunner{}, newFlowNetworkTestLeases())
	execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
	spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"] = "postgres://fc_test:secret@" + backend.Addr().String() + "/flow_test?sslmode=disable"
	network, err := provider.PrepareCall(context.Background(), execution, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
			t.Errorf("release relay: %v", err)
		}
	})
	clients := make([]net.Conn, 0, 4)
	for range 4 {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(network.RelayHost, strconvItoa(network.RelayPort)), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		clients = append(clients, conn)
	}
	for i, conn := range clients {
		message := "postgres-connection-" + strconv.Itoa(i) + "\n"
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.WriteString(conn, message); err != nil {
			t.Fatal(err)
		}
		buffer := make([]byte, len(message))
		if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != message {
			t.Fatalf("connection %d bytes = %q, err = %v", i, buffer, err)
		}
	}
}

func TestFlowNetworkCleanupFailureRetainsLeaseAndRetries(t *testing.T) {
	runner := &flowNetworkTestRunner{}
	leases := newFlowNetworkTestLeases()
	provider := flowNetworkTestProvider(t, "linux", runner, leases)
	execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
	network, err := provider.PrepareCall(context.Background(), execution, spec)
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	runner.fail = func(command flowNetworkTestCommand) error {
		if !failed && strings.Join(command.args, " ") == "link delete tf"+flowNetworkHash(spec.CallID)[:8] {
			failed = true
			return errors.New("injected Veth cleanup failure")
		}
		return nil
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err == nil {
		t.Fatal("expected cleanup failure")
	}
	active, released := leases.counts()
	if active != 1 || released != 0 {
		t.Fatalf("cleanup failure reused or released lease: active=%d released=%d", active, released)
	}
	runner.fail = nil
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
		t.Fatalf("cleanup retry failed: %v", err)
	}
	active, released = leases.counts()
	if active != 0 || released != 1 {
		t.Fatalf("retry lease counts: active=%d released=%d", active, released)
	}
	nftDeletes, vethDeletes := 0, 0
	for _, command := range runner.snapshot() {
		joined := strings.Join(command.args, " ")
		if strings.Contains(joined, "/test/nft delete table inet") {
			nftDeletes++
		}
		if strings.HasPrefix(joined, "link delete tf") {
			vethDeletes++
		}
	}
	if nftDeletes != 1 || vethDeletes != 2 {
		t.Fatalf("retry repeated successful cleanup or skipped failed cleanup: nft=%d veth=%d", nftDeletes, vethDeletes)
	}
}

func TestFlowNetworkLeaseReleaseFailureCanRetryWithoutRepeatingCleanup(t *testing.T) {
	runner := &flowNetworkTestRunner{}
	leases := newFlowNetworkTestLeases()
	leases.releaseErr = errors.New("temporary database failure")
	provider := flowNetworkTestProvider(t, "darwin", runner, leases)
	execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
	network, err := provider.PrepareCall(context.Background(), execution, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err == nil {
		t.Fatal("expected lease release failure")
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	active, released := leases.counts()
	if active != 0 || released != 1 {
		t.Fatal("retry did not release durable lease")
	}
}

func TestFlowNetworkConcurrentPreparationReservesCallOnce(t *testing.T) {
	const workers = 4
	leases := newFlowNetworkTestLeases()
	entered := make(chan struct{}, workers)
	proceed := make(chan struct{})
	var listenMu sync.Mutex
	listens := 0
	provider, err := newFlowNetworkProvider(FlowNetworkOptions{
		Platform: "darwin", Leases: leases,
		LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
			entered <- struct{}{}
			<-proceed
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
		Listen: func(network, address string) (net.Listener, error) {
			listenMu.Lock()
			listens++
			listenMu.Unlock()
			return net.Listen(network, address)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		spec    FlowProcessSpec
		network FlowNetwork
		err     error
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spec := flowNetworkTestSpec()
			network, err := provider.PrepareCall(context.Background(), flowNetworkTestExecution(), spec)
			results[i] = result{spec: spec, network: network, err: err}
		}()
	}
	for range workers {
		<-entered
	}
	close(proceed)
	wg.Wait()
	successes := 0
	for _, result := range results {
		if result.err == nil {
			successes++
			if err := provider.ReleaseCall(context.Background(), flowNetworkTestExecution(), result.spec, result.network); err != nil {
				t.Fatal(err)
			}
		}
	}
	if successes != 1 || listens != 1 {
		t.Fatalf("concurrent preparation succeeded %d times and opened %d listeners", successes, listens)
	}
}

func TestFlowNetworkRejectsMismatchedReleaseAndUnknownAllocation(t *testing.T) {
	leases := newFlowNetworkTestLeases()
	provider := flowNetworkTestProvider(t, "darwin", &flowNetworkTestRunner{}, leases)
	execution, spec := flowNetworkTestExecution(), flowNetworkTestSpec()
	network, err := provider.PrepareCall(context.Background(), execution, spec)
	if err != nil {
		t.Fatal(err)
	}
	wrong := network
	wrong.RelayPort++
	if err := provider.ReleaseCall(context.Background(), execution, spec, wrong); err == nil {
		t.Fatal("mismatched network identity was accepted")
	}
	unknown := flowNetworkTestSpec()
	unknown.CallID = "fc_other"
	if err := provider.ReleaseCall(context.Background(), execution, unknown, network); !errors.Is(err, ErrFlowNetworkAllocationState) {
		t.Fatalf("unknown allocation error = %v", err)
	}
	if err := provider.ReleaseCall(context.Background(), execution, spec, network); err != nil {
		t.Fatal(err)
	}
}

func TestFlowNetworkSubnetAllocationAndValidation(t *testing.T) {
	prefix := netip.MustParsePrefix("10.253.0.0/16")
	used := map[netip.Addr]struct{}{netip.MustParseAddr("10.253.0.0"): {}}
	candidate, ok := firstFreeFlowSubnet(prefix, used)
	if !ok || candidate.String() != "10.253.0.4/30" {
		t.Fatalf("candidate = %v, %v", candidate, ok)
	}
	for _, value := range []string{"10.253.0.0/31", "10.254.0.0/30", "10.253.0.4/29", "not-a-prefix"} {
		if _, err := validateAllocatedFlowSubnet(prefix, value); err == nil {
			t.Fatalf("invalid lease %q was accepted", value)
		}
	}
	host, peer := flowSubnetAddresses(candidate)
	if host != "10.253.0.5" || peer != "10.253.0.6" {
		t.Fatalf("addresses = %s, %s", host, peer)
	}
	leases := newFlowNetworkTestLeases()
	first, err := leases.AllocateFlowNetworkLease(context.Background(), "fc_first", prefix.String())
	if err != nil || first != "10.253.0.0/30" {
		t.Fatalf("first lease = %q, err = %v", first, err)
	}
	if err := leases.ReleaseFlowNetworkLease(context.Background(), "fc_first", first); err != nil {
		t.Fatal(err)
	}
	second, err := leases.AllocateFlowNetworkLease(context.Background(), "fc_second", prefix.String())
	if err != nil || second != first {
		t.Fatalf("released subnet was not reused: first=%q second=%q err=%v", first, second, err)
	}
}

func TestFlowNetworkPGLeaseReusesReleasedSubnet(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "network-lease-reuse")
	firstFlow := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	_, firstCall := seedFlowStoreExecution(t, s, firstFlow)
	secondFlow := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	_, secondCall := seedFlowStoreExecution(t, s, secondFlow)
	leases := &flowNetworkPGLeaseStore{db: s.db}
	prefix := "10.253.0.0/28"
	first, err := leases.AllocateFlowNetworkLease(context.Background(), firstCall.ID, prefix)
	if err != nil || first != "10.253.0.0/30" {
		t.Fatalf("first lease = %q, err %v", first, err)
	}
	if err := leases.ReleaseFlowNetworkLease(context.Background(), firstCall.ID, first); err != nil {
		t.Fatal(err)
	}
	second, err := leases.AllocateFlowNetworkLease(context.Background(), secondCall.ID, prefix)
	if err != nil || second != first {
		t.Fatalf("released lease was not reused: first=%q second=%q err=%v", first, second, err)
	}
	var rows int64
	if err := s.db.Model(&FlowNetworkLease{}).Where("subnet=?", first).Count(&rows).Error; err != nil || rows != 2 {
		t.Fatalf("historical lease rows = %d, err %v", rows, err)
	}
}

func TestFlowNetworkDarwinHostHasNoNetwork(t *testing.T) {
	runner := &flowNetworkTestRunner{}
	provider := flowNetworkTestProvider(t, "darwin", runner, newFlowNetworkTestLeases())
	execution := flowNetworkTestExecution()
	network, err := provider.PrepareHost(context.Background(), execution)
	if err != nil || !reflect.DeepEqual(network, FlowNetwork{}) {
		t.Fatalf("network = %#v, err = %v", network, err)
	}
	if len(runner.snapshot()) != 0 {
		t.Fatal("macOS host must not create a relay")
	}
	if err := provider.ReleaseHost(context.Background(), execution, network); err != nil {
		t.Fatal(err)
	}
}

func flowNetworkCommandText(commands []flowNetworkTestCommand) []string {
	out := make([]string, len(commands))
	for i, command := range commands {
		out[i] = strings.Join(command.args, " ")
	}
	return out
}

func strconvItoa(value int) string {
	return strconv.Itoa(value)
}
