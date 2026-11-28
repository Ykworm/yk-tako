package runengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const defaultFlowNetworkPrefix = "10.253.0.0/16"

var (
	ErrFlowNetworkUnavailable     = errors.New("Flow network isolation is unavailable")
	ErrFlowNetworkLeaseConflict   = errors.New("Flow network lease conflicts with an existing call")
	ErrFlowNetworkAllocationState = errors.New("Flow network allocation state is unavailable")
)

// FlowNetworkLeaseStore persists the subnet before any namespace is created and
// releases it only after the namespace, Veth, nft table and relay are gone.
// Implementations must make allocation atomic across engine replicas.
type FlowNetworkLeaseStore interface {
	AllocateFlowNetworkLease(context.Context, string, string) (string, error)
	ReleaseFlowNetworkLease(context.Context, string, string) error
}

// FlowNetworkCommandRunner is injectable so command construction and rollback
// can be tested without CAP_NET_ADMIN. Production uses shellFlowNetworkRunner.
type FlowNetworkCommandRunner interface {
	Run(context.Context, string, []string, io.Reader) ([]byte, error)
}

type shellFlowNetworkRunner struct{}

func (shellFlowNetworkRunner) Run(ctx context.Context, path string, args []string, stdin io.Reader) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = stdin
	return cmd.CombinedOutput()
}

// FlowNetworkOptions configures the production provider. Leases is mandatory:
// a process-local subnet allocator would reuse addresses after a restart and is
// not sufficient for the multi-replica deployment target.
type FlowNetworkOptions struct {
	Platform       string
	NetNSPrefix    string
	Leases         FlowNetworkLeaseStore
	Runner         FlowNetworkCommandRunner
	Executables    map[string]string
	Listen         func(network, address string) (net.Listener, error)
	Dial           func(context.Context, string, string) (net.Conn, error)
	LookupIP       func(context.Context, string) ([]net.IPAddr, error)
	CommandTimeout time.Duration
}

// NewFlowNetworkProvider constructs the real fail-closed provider. It does not
// create resources; PrepareHost/PrepareCall do that and roll back on failure.
// Pass it as FlowProcessOptions.Network; the older default provider in
// flow_v2_process.go is not a production fallback.
func NewFlowNetworkProvider(options FlowNetworkOptions) (FlowNetworkProvider, error) {
	return newFlowNetworkProvider(options)
}

// NewFlowNetworkProviderForStore is the assembly convenience for the existing
// engine Store. It uses flow_network_leases without adding another database.
func NewFlowNetworkProviderForStore(store *Store, options FlowNetworkOptions) (FlowNetworkProvider, error) {
	if store == nil || store.db == nil {
		return nil, errors.New("Flow network lease database is required")
	}
	options.Leases = &flowNetworkPGLeaseStore{db: store.db}
	return NewFlowNetworkProvider(options)
}

type flowNetworkProvider struct {
	platform       string
	prefix         netip.Prefix
	leases         FlowNetworkLeaseStore
	runner         FlowNetworkCommandRunner
	executables    map[string]string
	listen         func(string, string) (net.Listener, error)
	dial           func(context.Context, string, string) (net.Conn, error)
	lookupIP       func(context.Context, string) ([]net.IPAddr, error)
	commandTimeout time.Duration

	mu          sync.Mutex
	allocations map[string]*flowNetworkAllocation
}

var _ FlowNetworkProvider = (*flowNetworkProvider)(nil)

func newFlowNetworkProvider(options FlowNetworkOptions) (*flowNetworkProvider, error) {
	platform := options.Platform
	if platform == "" {
		platform = runtime.GOOS
	}
	if platform != "linux" && platform != "darwin" {
		return nil, fmt.Errorf("%w: unsupported platform", ErrFlowNetworkUnavailable)
	}
	if options.Leases == nil {
		return nil, errors.New("Flow network lease store is required")
	}
	prefixText := options.NetNSPrefix
	if prefixText == "" {
		prefixText = defaultFlowNetworkPrefix
	}
	prefix, err := netip.ParsePrefix(prefixText)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() < 0 || prefix.Bits() > 28 {
		return nil, errors.New("Flow network prefix must be an IPv4 prefix no narrower than /28")
	}
	prefix = prefix.Masked()
	timeout := options.CommandTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	runner := options.Runner
	if runner == nil {
		runner = shellFlowNetworkRunner{}
	}
	executables := make(map[string]string, len(options.Executables))
	for name, path := range options.Executables {
		if path == "" {
			return nil, fmt.Errorf("Flow network executable %s is required", name)
		}
		executables[name] = path
	}
	if platform == "linux" {
		for _, name := range []string{"ip", "nft", "sysctl"} {
			if executables[name] == "" {
				path, err := exec.LookPath(name)
				if err != nil {
					return nil, fmt.Errorf("find Flow network %s: %w", name, err)
				}
				executables[name], err = filepath.Abs(path)
				if err != nil {
					return nil, errors.New("resolve Flow network executable failed")
				}
			}
		}
	}
	listen := options.Listen
	if listen == nil {
		listen = net.Listen
	}
	dial := options.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: timeout}).DialContext
	}
	lookup := options.LookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	return &flowNetworkProvider{
		platform: platform, prefix: prefix, leases: options.Leases, runner: runner,
		executables: executables, listen: listen, dial: dial, lookupIP: lookup,
		commandTimeout: timeout, allocations: make(map[string]*flowNetworkAllocation),
	}, nil
}

func (p *flowNetworkProvider) PrepareHost(ctx context.Context, execution FlowDriverExecution) (FlowNetwork, error) {
	if err := ctx.Err(); err != nil {
		return FlowNetwork{}, err
	}
	if execution.ID == "" || execution.FlowID == "" || execution.AttemptID != execution.ID || execution.DriverLeaseEpoch <= 0 {
		return FlowNetwork{}, errors.New("invalid Flow execution identity")
	}
	key := execution.ID
	name := "tfn" + flowNetworkHash(execution.ID)[:8]
	allocation := &flowNetworkAllocation{key: key, namespace: name, released: p.platform == "darwin"}
	p.mu.Lock()
	if p.allocations[key] != nil {
		p.mu.Unlock()
		return FlowNetwork{}, errors.New("Flow host network is already allocated")
	}
	// Reserve the identity before running commands so concurrent PrepareHost
	// calls cannot delete each other's namespace or allocation state.
	p.allocations[key] = allocation
	p.mu.Unlock()
	if p.platform == "darwin" {
		// BuildHostLaunch has no relay and its deny-default profile contains no
		// network-outbound rule. There is no host listener to expose here.
		return FlowNetwork{}, nil
	}
	if err := p.run(ctx, "ip", []string{"netns", "add", name}, nil); err != nil {
		p.removeAllocation(key)
		return FlowNetwork{}, errors.New("create Flow host network namespace failed")
	}
	allocation.namespaceCreated = true
	if err := p.run(ctx, "ip", []string{"netns", "exec", name, p.executables["ip"], "link", "set", "lo", "up"}, nil); err != nil {
		cleanupErr := p.cleanupNamespace(context.Background(), allocation)
		if cleanupErr == nil {
			p.removeAllocation(key)
		}
		return FlowNetwork{}, errors.Join(errors.New("configure Flow host loopback failed"), cleanupErr)
	}
	return FlowNetwork{Namespace: name}, nil
}

// PrepareCall also rewrites TAKO_FLOW_BOOTSTRAP_DSN in the supplied Env map to
// the relay endpoint. This is the existing process interface's birth-bundle
// carrier; callers must treat the map as owned by the process adapter.
func (p *flowNetworkProvider) PrepareCall(ctx context.Context, execution FlowDriverExecution, spec FlowProcessSpec) (network FlowNetwork, err error) {
	if err := ctx.Err(); err != nil {
		return FlowNetwork{}, err
	}
	if execution.ID == "" || execution.FlowID == "" || execution.AttemptID != execution.ID || execution.DriverLeaseEpoch <= 0 ||
		spec.CallID == "" || spec.ExecutionID != execution.ID || spec.Env == nil {
		return FlowNetwork{}, errors.New("invalid Flow call network identity")
	}
	if callID, ok := spec.Env["TAKO_FLOW_CALL_ID"]; ok && callID != spec.CallID {
		return FlowNetwork{}, errors.New("Flow call environment identity mismatch")
	}
	if callID, ok := spec.Env["TAKO_FLOW_EXECUTION_ID"]; ok && callID != execution.ID {
		return FlowNetwork{}, errors.New("Flow execution environment identity mismatch")
	}
	key := execution.ID + "\x00" + spec.CallID

	childDSN := spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"]
	if childDSN == "" {
		return FlowNetwork{}, errors.New("Flow call PostgreSQL DSN is required")
	}
	config, err := pgx.ParseConfig(childDSN)
	if err != nil {
		return FlowNetwork{}, errors.New("parse Flow call PostgreSQL DSN failed")
	}
	target, err := p.localPGAddress(ctx, config)
	if err != nil {
		return FlowNetwork{}, err
	}
	// Validate the DSN form before creating resources. The final port is not
	// known until the relay listener is bound.
	if _, err := flowRelayPGDSN(childDSN, "127.0.0.1", 1); err != nil {
		return FlowNetwork{}, err
	}
	allocation := &flowNetworkAllocation{key: key, callID: spec.CallID, target: target}
	p.mu.Lock()
	if p.allocations[key] != nil {
		p.mu.Unlock()
		return FlowNetwork{}, errors.New("Flow call network is already allocated")
	}
	p.allocations[key] = allocation
	p.mu.Unlock()
	subnet, err := p.leases.AllocateFlowNetworkLease(ctx, spec.CallID, p.prefix.String())
	if err != nil {
		p.removeAllocation(key)
		return FlowNetwork{}, errors.New("persist Flow network lease failed")
	}
	leaseSubnet, err := validateAllocatedFlowSubnet(p.prefix, subnet)
	if err != nil {
		releaseErr := p.releaseLease(context.Background(), spec.CallID, subnet)
		if releaseErr == nil {
			p.removeAllocation(key)
		}
		return FlowNetwork{}, errors.Join(err, releaseErr)
	}
	allocation.subnet = subnet
	success := false
	defer func() {
		if success {
			return
		}
		cleanupErr := p.cleanupCall(context.Background(), allocation)
		var leaseErr error
		if cleanupErr == nil {
			leaseErr = p.releaseLease(context.Background(), spec.CallID, subnet)
		}
		// Keep both the allocation and durable lease if rollback or release
		// fails. Reusing the subnet while old OS resources may still exist would
		// violate isolation; a later retry must not silently fall back.
		if cleanupErr == nil && leaseErr == nil {
			p.removeAllocation(key)
		}
		err = errors.Join(err, cleanupErr, leaseErr)
	}()

	relayHost := "127.0.0.1"
	if p.platform == "linux" {
		allocation.namespace = "tfn" + flowNetworkHash(spec.CallID)[:8]
		allocation.hostVeth = "tf" + flowNetworkHash(spec.CallID)[:8]
		allocation.peerVeth = "tp" + flowNetworkHash(spec.CallID)[:8]
		allocation.hostIP, allocation.peerIP = flowSubnetAddresses(leaseSubnet)
		relayHost = allocation.hostIP
		if err := p.prepareLinux(ctx, allocation); err != nil {
			return FlowNetwork{}, err
		}
	}

	listener, err := p.listen(flowRelayNetwork(p.platform), net.JoinHostPort(relayHost, "0"))
	if err != nil {
		return FlowNetwork{}, errors.New("listen on isolated Flow PostgreSQL relay failed")
	}
	allocation.listener = listener
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || address.Port < 1 || address.Port > 65535 {
		return FlowNetwork{}, errors.New("Flow PostgreSQL relay returned an invalid port")
	}
	port := address.Port
	allocation.port = port
	if p.platform == "linux" {
		allocation.nftAttempted = true
		rules := flowLinuxNftRules(allocation)
		if err := p.run(ctx, "ip", []string{"netns", "exec", allocation.namespace, p.executables["nft"], "-f", "-"}, strings.NewReader(rules)); err != nil {
			return FlowNetwork{}, errors.New("install Flow network default-deny rules failed")
		}
	}

	relayDSN, err := flowRelayPGDSN(childDSN, relayHost, port)
	if err != nil {
		return FlowNetwork{}, err
	}
	// FlowProcessSpec.Env is the only existing carrier for the rewritten birth
	// DSN. The adapter reads this same map after PrepareCall succeeds.
	spec.Env["TAKO_FLOW_BOOTSTRAP_DSN"] = relayDSN
	allocation.relay = &flowNetworkRelay{
		listener: listener, dial: p.dial, target: target,
		allowedPeer: allocation.peerIP, commandTimeout: p.commandTimeout,
	}
	allocation.relay.start()
	success = true
	return FlowNetwork{Namespace: allocation.namespace, RelayHost: relayHost, RelayPort: port, Subnet: subnet}, nil
}

func (p *flowNetworkProvider) prepareLinux(ctx context.Context, a *flowNetworkAllocation) error {
	if err := p.run(ctx, "ip", []string{"netns", "add", a.namespace}, nil); err != nil {
		return errors.New("create Flow call network namespace failed")
	}
	a.namespaceCreated = true
	if err := p.run(ctx, "ip", []string{"link", "add", a.hostVeth, "type", "veth", "peer", "name", a.peerVeth}, nil); err != nil {
		return errors.New("create Flow call Veth failed")
	}
	a.vethCreated = true
	if err := p.run(ctx, "ip", []string{"link", "set", a.peerVeth, "netns", a.namespace}, nil); err != nil {
		return errors.New("move Flow call Veth peer into namespace failed")
	}
	if err := p.run(ctx, "ip", []string{"addr", "add", a.hostIP + "/30", "dev", a.hostVeth}, nil); err != nil {
		return errors.New("configure Flow call host address failed")
	}
	if err := p.run(ctx, "ip", []string{"link", "set", a.hostVeth, "up"}, nil); err != nil {
		return errors.New("enable Flow call host Veth failed")
	}
	if err := p.run(ctx, "ip", []string{"netns", "exec", a.namespace, p.executables["ip"], "link", "set", "lo", "up"}, nil); err != nil {
		return errors.New("configure Flow call loopback failed")
	}
	if err := p.run(ctx, "ip", []string{"netns", "exec", a.namespace, p.executables["ip"], "addr", "add", a.peerIP + "/30", "dev", a.peerVeth}, nil); err != nil {
		return errors.New("configure Flow call namespace address failed")
	}
	if err := p.run(ctx, "ip", []string{"netns", "exec", a.namespace, p.executables["ip"], "link", "set", a.peerVeth, "up"}, nil); err != nil {
		return errors.New("enable Flow call namespace Veth failed")
	}
	for _, name := range []string{"all", "default", "lo"} {
		key := "net.ipv6.conf." + name + ".disable_ipv6"
		if err := p.run(ctx, "ip", []string{"netns", "exec", a.namespace, p.executables["sysctl"], "-w", key + "=1"}, nil); err != nil {
			return errors.New("disable Flow call IPv6 failed")
		}
	}
	return nil
}

func (p *flowNetworkProvider) ReleaseHost(ctx context.Context, execution FlowDriverExecution, network FlowNetwork) error {
	if execution.ID == "" {
		return errors.New("invalid Flow host release identity")
	}
	key := execution.ID
	p.mu.Lock()
	a := p.allocations[key]
	p.mu.Unlock()
	if a == nil {
		return ErrFlowNetworkAllocationState
	}
	a.releaseMu.Lock()
	defer a.releaseMu.Unlock()
	if a.released {
		return nil
	}
	if network.Namespace != a.namespace || network.RelayHost != "" || network.RelayPort != 0 || network.Subnet != "" || len(network.ToolRoots) != 0 {
		return errors.New("Flow host network identity mismatch")
	}
	if err := p.cleanupNamespace(context.Background(), a); err != nil {
		return err
	}
	a.released = true
	return nil
}

func (p *flowNetworkProvider) ReleaseCall(ctx context.Context, execution FlowDriverExecution, spec FlowProcessSpec, network FlowNetwork) error {
	if execution.ID == "" || spec.CallID == "" || spec.ExecutionID != execution.ID {
		return errors.New("invalid Flow call release identity")
	}
	key := execution.ID + "\x00" + spec.CallID
	p.mu.Lock()
	a := p.allocations[key]
	p.mu.Unlock()
	if a == nil {
		return ErrFlowNetworkAllocationState
	}
	a.releaseMu.Lock()
	defer a.releaseMu.Unlock()
	if a.released {
		return nil
	}
	relayHost := "127.0.0.1"
	if p.platform == "linux" {
		relayHost = a.hostIP
	}
	if a.subnet != network.Subnet || a.namespace != network.Namespace || a.port != network.RelayPort || relayHost != network.RelayHost || len(network.ToolRoots) != 0 {
		return errors.New("Flow call network identity mismatch")
	}
	if cleanupErr := p.cleanupCall(context.Background(), a); cleanupErr != nil {
		return cleanupErr
	}
	if err := p.releaseLease(context.Background(), spec.CallID, a.subnet); err != nil {
		return err
	}
	a.released = true
	return nil
}

func (p *flowNetworkProvider) cleanupCall(ctx context.Context, a *flowNetworkAllocation) error {
	var result error
	if a.relay != nil {
		result = errors.Join(result, a.relay.close())
	} else if a.listener != nil {
		result = errors.Join(result, a.listener.Close())
	}
	if p.platform == "linux" {
		result = errors.Join(result, p.cleanupNamespace(ctx, a))
	}
	return result
}

func (p *flowNetworkProvider) cleanupNamespace(ctx context.Context, a *flowNetworkAllocation) error {
	var result error
	if a.nftAttempted {
		table := "tako_" + flowNetworkHash(a.callIDOrHost())[:8]
		if err := p.run(ctx, "ip", []string{"netns", "exec", a.namespace, p.executables["nft"], "delete", "table", "inet", table}, nil); err != nil {
			result = errors.Join(result, err)
		} else {
			a.nftAttempted = false
		}
	}
	if a.vethCreated {
		if err := p.run(ctx, "ip", []string{"link", "delete", a.hostVeth}, nil); err != nil {
			result = errors.Join(result, err)
		} else {
			a.vethCreated = false
		}
	}
	if a.namespaceCreated {
		if err := p.run(ctx, "ip", []string{"netns", "delete", a.namespace}, nil); err != nil {
			result = errors.Join(result, err)
		} else {
			a.namespaceCreated = false
		}
	}
	return result
}

func (a *flowNetworkAllocation) callIDOrHost() string {
	if a.callID != "" {
		return a.callID
	}
	return strings.TrimPrefix(a.namespace, "tfn")
}

func (p *flowNetworkProvider) run(ctx context.Context, executable string, args []string, stdin io.Reader) error {
	cleanupCtx, cancel := context.WithTimeout(ctx, p.commandTimeout)
	defer cancel()
	if _, err := p.runner.Run(cleanupCtx, p.executables[executable], args, stdin); err != nil {
		return fmt.Errorf("Flow network command %s failed", executable)
	}
	return nil
}

func (p *flowNetworkProvider) releaseLease(ctx context.Context, callID, subnet string) error {
	cleanupCtx, cancel := context.WithTimeout(ctx, p.commandTimeout)
	defer cancel()
	if err := p.leases.ReleaseFlowNetworkLease(cleanupCtx, callID, subnet); err != nil {
		return errors.New("release Flow network lease failed")
	}
	return nil
}

func (p *flowNetworkProvider) removeAllocation(key string) {
	p.mu.Lock()
	delete(p.allocations, key)
	p.mu.Unlock()
}

func (p *flowNetworkProvider) localPGAddress(ctx context.Context, config *pgx.ConnConfig) (string, error) {
	if config == nil || config.Host == "" || strings.HasPrefix(config.Host, "/") {
		return "", errors.New("Flow PostgreSQL relay requires a local TCP server")
	}
	addresses, err := p.lookupIP(ctx, config.Host)
	if err != nil || len(addresses) == 0 {
		return "", errors.New("resolve local Flow PostgreSQL address failed")
	}
	var selected net.IP
	for _, address := range addresses {
		if !address.IP.IsLoopback() {
			return "", errors.New("Flow PostgreSQL relay target must be loopback")
		}
		if selected == nil || (selected.To4() == nil && address.IP.To4() != nil) {
			selected = address.IP
		}
	}
	port := config.Port
	if port == 0 {
		port = 5432
	}
	return net.JoinHostPort(selected.String(), strconv.Itoa(int(port))), nil
}

type flowNetworkAllocation struct {
	key              string
	callID           string
	subnet           string
	namespace        string
	hostVeth         string
	peerVeth         string
	hostIP           string
	peerIP           string
	target           string
	port             int
	listener         net.Listener
	relay            *flowNetworkRelay
	namespaceCreated bool
	vethCreated      bool
	nftAttempted     bool
	released         bool
	releaseMu        sync.Mutex
}

func flowRelayPGDSN(childDSN, relayHost string, port int) (string, error) {
	u, err := url.Parse(childDSN)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" || port < 1 || port > 65535 {
		return "", errors.New("Flow call PostgreSQL DSN must be a TCP postgres URL")
	}
	u.Host = net.JoinHostPort(relayHost, strconv.Itoa(port))
	return u.String(), nil
}

func flowRelayNetwork(platform string) string {
	if platform == "darwin" {
		return "tcp4"
	}
	return "tcp"
}

func validateAllocatedFlowSubnet(prefix netip.Prefix, value string) (netip.Prefix, error) {
	subnet, err := netip.ParsePrefix(value)
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() != 30 || !prefix.Contains(subnet.Addr()) || subnet != subnet.Masked() {
		return netip.Prefix{}, errors.New("Flow network lease returned an invalid /30")
	}
	return subnet, nil
}

func flowSubnetAddresses(subnet netip.Prefix) (string, string) {
	base := subnet.Masked().Addr()
	return base.Next().String(), base.Next().Next().String()
}

func flowLinuxNftRules(a *flowNetworkAllocation) string {
	table := "tako_" + flowNetworkHash(a.callID)[:8]
	return fmt.Sprintf(`table inet %s {
 chain output {
  type filter hook output priority 0; policy drop;
  oifname "lo" accept
  meta l4proto arp accept
  ct state established,related accept
  ip daddr %s tcp dport %d accept
 }
 chain input {
  type filter hook input priority 0; policy drop;
  iifname "lo" accept
  meta l4proto arp accept
  ct state established,related accept
 }
 chain forward { type filter hook forward priority 0; policy drop; }
}
`, table, a.hostIP, a.port)
}

type flowNetworkRelay struct {
	listener       net.Listener
	dial           func(context.Context, string, string) (net.Conn, error)
	target         string
	allowedPeer    string
	commandTimeout time.Duration

	mu            sync.Mutex
	conns         map[net.Conn]struct{}
	activeClients int
	closed        bool
	wg            sync.WaitGroup
}

func (r *flowNetworkRelay) start() {
	r.mu.Lock()
	r.conns = make(map[net.Conn]struct{})
	r.mu.Unlock()
	r.wg.Add(1)
	go r.accept()
}

func (r *flowNetworkRelay) accept() {
	defer r.wg.Done()
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return
		}
		if !r.acceptable(conn) {
			_ = conn.Close()
			continue
		}
		if !r.addClient(conn) {
			_ = conn.Close()
			continue
		}
		r.wg.Add(1)
		go r.forward(conn)
	}
}

func (r *flowNetworkRelay) acceptable(conn net.Conn) bool {
	if r.allowedPeer == "" {
		return true
	}
	host, _, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return false
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return address.Unmap() == netip.MustParseAddr(r.allowedPeer).Unmap()
}

func (r *flowNetworkRelay) addClient(conn net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	// 角色只允许 3 条连接；中转器多放 1 条，让第 4 条到达 PostgreSQL 并收到其标准拒绝。
	if r.closed || r.activeClients >= 4 {
		return false
	}
	r.activeClients++
	r.conns[conn] = struct{}{}
	return true
}

func (r *flowNetworkRelay) removeClient(conn net.Conn) {
	r.mu.Lock()
	delete(r.conns, conn)
	r.activeClients--
	r.mu.Unlock()
}

func (r *flowNetworkRelay) addConn(conn net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.conns[conn] = struct{}{}
	return true
}

func (r *flowNetworkRelay) removeConn(conn net.Conn) {
	r.mu.Lock()
	delete(r.conns, conn)
	r.mu.Unlock()
}

func (r *flowNetworkRelay) forward(client net.Conn) {
	defer r.wg.Done()
	defer r.removeClient(client)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), r.commandTimeout)
	backend, err := r.dial(ctx, "tcp", r.target)
	cancel()
	if err != nil {
		return
	}
	if !r.addConn(backend) {
		_ = backend.Close()
		return
	}
	defer r.removeConn(backend)
	defer backend.Close()

	copies := sync.WaitGroup{}
	copies.Add(2)
	go func() {
		defer copies.Done()
		_, _ = io.Copy(backend, client)
		_ = closeWrite(backend)
	}()
	go func() {
		defer copies.Done()
		_, _ = io.Copy(client, backend)
		_ = closeWrite(client)
	}()
	copies.Wait()
}

func closeWrite(conn net.Conn) error {
	if value, ok := conn.(interface{ CloseWrite() error }); ok {
		return value.CloseWrite()
	}
	return nil
}

func (r *flowNetworkRelay) close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	conns := make([]net.Conn, 0, len(r.conns))
	for conn := range r.conns {
		conns = append(conns, conn)
	}
	r.mu.Unlock()
	var result error
	if err := r.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		result = errors.Join(result, err)
	}
	for _, conn := range conns {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			result = errors.Join(result, err)
		}
	}
	r.wg.Wait()
	return result
}

// flowNetworkPGLeaseStore allocates /30s under a prefix-scoped PostgreSQL
// advisory transaction lock. The unique subnet index remains the final guard
// against writers that do not use this allocator.
type flowNetworkPGLeaseStore struct {
	db *gorm.DB
}

var _ FlowNetworkLeaseStore = (*flowNetworkPGLeaseStore)(nil)

func (s *flowNetworkPGLeaseStore) AllocateFlowNetworkLease(ctx context.Context, callID, prefixText string) (string, error) {
	prefix, err := netip.ParsePrefix(prefixText)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() < 0 || prefix.Bits() > 28 || callID == "" {
		return "", errors.New("invalid Flow network lease request")
	}
	prefix = prefix.Masked()
	for attempt := 0; attempt < 8; attempt++ {
		var subnet string
		err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "flow-network:"+prefix.String()).Error; err != nil {
				return err
			}
			var existing FlowNetworkLease
			err := tx.Where("call_id=?", callID).First(&existing).Error
			if err == nil {
				if existing.ReleasedAt != nil {
					return ErrFlowNetworkLeaseConflict
				}
				_, err = validateAllocatedFlowSubnet(prefix, existing.Subnet)
				subnet = existing.Subnet
				return err
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			var allocated []FlowNetworkLease
			if err := tx.Where("released_at IS NULL AND subnet::cidr <<= ?::cidr", prefix.String()).Find(&allocated).Error; err != nil {
				return err
			}
			used := make(map[netip.Addr]struct{}, len(allocated))
			for _, lease := range allocated {
				candidate, err := netip.ParsePrefix(lease.Subnet)
				if err != nil || !candidate.Addr().Is4() || candidate.Bits() != 30 || !prefix.Contains(candidate.Addr()) || candidate != candidate.Masked() {
					return errors.New("invalid allocated Flow network lease")
				}
				used[candidate.Addr()] = struct{}{}
			}
			candidate, ok := firstFreeFlowSubnet(prefix, used)
			if !ok {
				return errors.New("Flow network prefix has no free /30")
			}
			now := time.Now().UTC()
			if err := tx.Create(&FlowNetworkLease{CallID: callID, Subnet: candidate.String(), CreatedAt: &now}).Error; err != nil {
				return err
			}
			subnet = candidate.String()
			return nil
		})
		if err == nil {
			return subnet, nil
		}
		if !errors.Is(err, gorm.ErrDuplicatedKey) {
			return "", err
		}
	}
	return "", ErrFlowNetworkLeaseConflict
}

func (s *flowNetworkPGLeaseStore) ReleaseFlowNetworkLease(ctx context.Context, callID, subnet string) error {
	if callID == "" || subnet == "" {
		return errors.New("invalid Flow network lease release")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var lease FlowNetworkLease
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("call_id=?", callID).First(&lease).Error
		if err != nil {
			return err
		}
		if lease.Subnet != subnet {
			return ErrFlowNetworkLeaseConflict
		}
		if lease.ReleasedAt != nil {
			return nil
		}
		now := time.Now().UTC()
		return tx.Model(&FlowNetworkLease{}).Where("call_id=? AND released_at IS NULL", callID).Update("released_at", now).Error
	})
}

func firstFreeFlowSubnet(prefix netip.Prefix, used map[netip.Addr]struct{}) (netip.Prefix, bool) {
	candidate := netip.PrefixFrom(prefix.Masked().Addr(), 30)
	for prefix.Contains(candidate.Addr()) {
		if _, exists := used[candidate.Addr()]; !exists && candidate.Addr().Next().Next().Next().IsValid() && prefix.Contains(candidate.Addr().Next().Next().Next()) {
			return candidate, true
		}
		candidate = netip.PrefixFrom(candidate.Addr().Next().Next().Next().Next(), 30)
	}
	return netip.Prefix{}, false
}
