package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/caarlos0/env/v11"
)

// Executor is serve-executor's settings (docs/specs/privileged-actions.md): its own database login,
// the owner whose actions it runs, the 1Password service account token, the namespaces it may
// write Secrets in, and whether it runs the k8s.* types. It needs nothing of serve-api's, and serve-api has none of these.
type Executor struct {
	DB      Database
	OwnerID string `env:"MAINLOOP_OWNER_ID" envDefault:"local-dev-user"`
	// OnePasswordToken is a 1Password Service Account token: read-only, or with write access to the
	// kubernetes vault when OnePasswordWrite is on.
	OnePasswordToken Secret `env:"MAINLOOP_EXECUTOR_OP_TOKEN"`
	// SecretNamespaceList is the comma-separated namespaces onepassword.item_to_secret may write
	// Secrets in. Empty allows none.
	SecretNamespaceList string   `env:"MAINLOOP_EXECUTOR_SECRET_NAMESPACES"`
	SecretNamespaces    []string `env:"-"`
	// Namespace is the executor's own, where its narrow ServiceAccounts live; the k8s.* types never
	// change it. The chart sets it from the pod's namespace.
	Namespace string `env:"MAINLOOP_EXECUTOR_NAMESPACE"`
	// Kubernetes turns on the k8s.* types: the executor mints tokens for its narrow ServiceAccounts.
	Kubernetes ExactTrue `env:"MAINLOOP_EXECUTOR_KUBERNETES_ENABLED"`
	// Cluster names the cluster the executor acts on, for the cards.
	Cluster string `env:"MAINLOOP_EXECUTOR_CLUSTER"`
	// Omni turns on command.omnictl and command.talosctl, through Omni at OmniEndpoint with the
	// service-account key OmniKey (role Admin). talosctl may act on OmniClusters only.
	Omni            ExactTrue `env:"MAINLOOP_EXECUTOR_OMNI_ENABLED"`
	OmniEndpoint    string    `env:"MAINLOOP_EXECUTOR_OMNI_ENDPOINT"`
	OmniKey         Secret    `env:"MAINLOOP_EXECUTOR_OMNI_KEY"`
	OmniClusterList string    `env:"MAINLOOP_EXECUTOR_OMNI_CLUSTERS"`
	OmniClusters    []string  `env:"-"`
	// ApprovalKeys pins the phones' approval keys, a JSON array of P-256 JWKs with the device id
	// as kid. With any pinned, the executor runs only actions whose approval one of them signed
	// (docs/specs/privileged-actions.md, "Signed approvals"). Public keys, not secrets.
	ApprovalKeys string `env:"MAINLOOP_PRIVILEGED_APPROVAL_KEYS"`
	// ApprovalsMode is "web" (no key pinned; the executor runs approvals the web app recorded) or
	// "signed" (a key pinned; it refuses every action without a pinned key's signature). Required:
	// the executor refuses to start without it.
	ApprovalsMode ApprovalsMode `env:"MAINLOOP_PRIVILEGED_APPROVALS_MODE"`
	// SSH turns on command.ssh: the hosts in SSHHostList ("name=address:port,..."; addresses are
	// IP literals), each with its credential's files (private-key, user, known-hosts) in
	// SSHDir/<name>/.
	SSH         ExactTrue `env:"MAINLOOP_EXECUTOR_SSH_ENABLED"`
	SSHHostList string    `env:"MAINLOOP_EXECUTOR_SSH_HOSTS"`
	SSHDir      string    `env:"MAINLOOP_EXECUTOR_SSH_DIR" envDefault:"/etc/mainloop-executor/ssh"`
	SSHHosts    []SSHHost `env:"-"`
	// UniFi turns on http.unifi: the console at UniFiAddressText (an IP address and port), with its
	// credential's files (api-key, certificate) in UniFiDir.
	UniFi            ExactTrue      `env:"MAINLOOP_EXECUTOR_UNIFI_ENABLED"`
	UniFiAddressText string         `env:"MAINLOOP_EXECUTOR_UNIFI_ADDRESS"`
	UniFiDir         string         `env:"MAINLOOP_EXECUTOR_UNIFI_DIR" envDefault:"/etc/mainloop-executor/unifi"`
	UniFiAddress     netip.AddrPort `env:"-"`
	// OnePasswordWrite turns on onepassword.item_create and onepassword.item_update: the token
	// above may write the kubernetes vault. OnePasswordGuardedItemList are the item-title globs
	// (comma-separated) it never changes; the default list (executor, 1Password operator and
	// op-gate items) when empty.
	OnePasswordWrite           ExactTrue `env:"MAINLOOP_EXECUTOR_OP_WRITE_ENABLED"`
	OnePasswordGuardedItemList string    `env:"MAINLOOP_EXECUTOR_OP_WRITE_GUARDED_ITEMS"`
	OnePasswordGuardedItems    []string  `env:"-"`
	// DataNamespaceList are namespaces (comma-separated) beside prod Mainloop's own (`mainloop`,
	// always guarded) whose Postgres and volumes no kubectl or command.exec run execs into,
	// port-forwards to or deletes.
	DataNamespaceList string   `env:"MAINLOOP_EXECUTOR_DATA_NAMESPACES"`
	DataNamespaces    []string `env:"-"`
	// Toolbox turns on command.exec: scripts run in pods of ToolboxImage (pinned by digest) in
	// ToolboxNamespace, through the executor's toolbox account.
	Toolbox            ExactTrue `env:"MAINLOOP_EXECUTOR_TOOLBOX_ENABLED"`
	ToolboxImage       string    `env:"MAINLOOP_EXECUTOR_TOOLBOX_IMAGE"`
	ToolboxNamespace   string    `env:"MAINLOOP_EXECUTOR_TOOLBOX_NAMESPACE" envDefault:"mainloop-toolbox"`
	ToolboxPullSecrets string    `env:"MAINLOOP_EXECUTOR_TOOLBOX_PULL_SECRETS"`
	// ToolboxProxyImage turns on cluster reach for command.exec: the image (by digest, the
	// executor's own) of the kube proxy sidecar. It needs Kubernetes, whose admin account the
	// proxy's token is minted for.
	ToolboxProxyImage string `env:"MAINLOOP_EXECUTOR_TOOLBOX_PROXY_IMAGE"`
	// ToolboxSecrets lets a run take 1Password fields as files and name the hosts it may reach.
	// ToolboxGuardedItemList are the item-title globs (comma-separated) no run may take; the default
	// list (executor, 1Password operator and op-gate items) when empty.
	ToolboxSecrets         ExactTrue `env:"MAINLOOP_EXECUTOR_TOOLBOX_SECRETS_ENABLED"`
	ToolboxGuardedItemList string    `env:"MAINLOOP_EXECUTOR_TOOLBOX_GUARDED_ITEMS"`
	ToolboxGuardedItems    []string  `env:"-"`
	ToolboxPullSecretSet   []string  `env:"-"`
}

// parseNamespaces reads a comma-separated list of namespace names.
func parseNamespaces(name, list string) ([]string, []error) {
	var out []string
	var errs []error
	for _, ns := range strings.Split(list, ",") {
		if ns = strings.TrimSpace(ns); ns == "" {
			continue
		}
		if !dnsLabel.MatchString(ns) {
			errs = append(errs, fmt.Errorf("%s: %q is not a namespace name", name, ns))
			continue
		}
		out = append(out, ns)
	}
	return out, errs
}

// guardedItemRE is a glob over an item's title.
var guardedItemRE = regexp.MustCompile(`^[A-Za-z0-9_.*-]{1,100}$`)

// parseGuardedItems reads a comma-separated list of item-title globs.
func parseGuardedItems(name, list string) ([]string, []error) {
	var out []string
	var errs []error
	for _, g := range strings.Split(list, ",") {
		if g = strings.TrimSpace(g); g == "" {
			continue
		}
		if !guardedItemRE.MatchString(g) {
			errs = append(errs, fmt.Errorf("%s: %q is not an item-title glob (letters, digits, '-', '_', '.', '*')", name, g))
			continue
		}
		out = append(out, g)
	}
	return out, errs
}

// toolboxImageRE is an image reference pinned by digest.
var toolboxImageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9./_:-]*@sha256:[a-f0-9]{64}$`)

// LoadExecutor reads and validates serve-executor's settings from the process environment.
func LoadExecutor() (*Executor, error) {
	return ParseExecutor(nil)
}

// ParseExecutor reads the given variables; a nil map means the process environment.
func ParseExecutor(vars map[string]string) (*Executor, error) {
	e := &Executor{}
	opts := env.Options{Environment: vars}
	if vars == nil {
		opts.Environment = environ()
	}
	if err := env.ParseWithOptions(e, opts); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var errs []error
	if e.OwnerID = strings.TrimSpace(e.OwnerID); e.OwnerID == "" {
		errs = append(errs, errors.New("MAINLOOP_OWNER_ID must not be blank"))
	}
	if strings.TrimSpace(e.OnePasswordToken.Reveal()) == "" {
		errs = append(errs, errors.New("MAINLOOP_EXECUTOR_OP_TOKEN is required"))
	}
	for _, ns := range strings.Split(e.SecretNamespaceList, ",") {
		if ns = strings.TrimSpace(ns); ns == "" {
			continue
		}
		if !dnsLabel.MatchString(ns) {
			errs = append(errs, fmt.Errorf("MAINLOOP_EXECUTOR_SECRET_NAMESPACES: %q is not a namespace name", ns))
			continue
		}
		e.SecretNamespaces = append(e.SecretNamespaces, ns)
	}
	var derrs []error
	e.DataNamespaces, derrs = parseNamespaces("MAINLOOP_EXECUTOR_DATA_NAMESPACES", e.DataNamespaceList)
	errs = append(errs, derrs...)
	e.Namespace, e.Cluster = strings.TrimSpace(e.Namespace), strings.TrimSpace(e.Cluster)
	if bool(e.Kubernetes) && !dnsLabel.MatchString(e.Namespace) {
		errs = append(errs, errors.New("MAINLOOP_EXECUTOR_NAMESPACE must be the executor's namespace when MAINLOOP_EXECUTOR_KUBERNETES_ENABLED is true"))
	}
	if e.Omni {
		e.OmniEndpoint = strings.TrimSpace(e.OmniEndpoint)
		if u, err := url.Parse(e.OmniEndpoint); err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" && u.Path != "/" {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_OMNI_ENDPOINT must be Omni's https URL when MAINLOOP_EXECUTOR_OMNI_ENABLED is true"))
		}
		if strings.TrimSpace(e.OmniKey.Reveal()) == "" {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_OMNI_KEY is required when MAINLOOP_EXECUTOR_OMNI_ENABLED is true"))
		}
		for _, c := range strings.Split(e.OmniClusterList, ",") {
			if c = strings.TrimSpace(c); c == "" {
				continue
			}
			if !dnsLabel.MatchString(c) {
				errs = append(errs, fmt.Errorf("MAINLOOP_EXECUTOR_OMNI_CLUSTERS: %q is not a cluster name", c))
				continue
			}
			e.OmniClusters = append(e.OmniClusters, c)
		}
	}
	if e.SSH {
		hosts, err := parseSSHHosts(e.SSHHostList)
		if err != nil {
			errs = append(errs, err)
		}
		e.SSHHosts = hosts
		if !filepath.IsAbs(e.SSHDir) {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_SSH_DIR must be an absolute path"))
		}
	}
	if e.OnePasswordWrite {
		var gerrs []error
		e.OnePasswordGuardedItems, gerrs = parseGuardedItems("MAINLOOP_EXECUTOR_OP_WRITE_GUARDED_ITEMS", e.OnePasswordGuardedItemList)
		errs = append(errs, gerrs...)
	}
	if e.UniFi {
		ap, err := netip.ParseAddrPort(strings.TrimSpace(e.UniFiAddressText))
		if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_UNIFI_ADDRESS must be the console's IP address and port when MAINLOOP_EXECUTOR_UNIFI_ENABLED is true"))
		}
		e.UniFiAddress = ap
		if !filepath.IsAbs(e.UniFiDir) {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_UNIFI_DIR must be an absolute path"))
		}
	}
	if e.Toolbox {
		e.ToolboxImage, e.ToolboxNamespace = strings.TrimSpace(e.ToolboxImage), strings.TrimSpace(e.ToolboxNamespace)
		if !dnsLabel.MatchString(e.Namespace) {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_NAMESPACE must be the executor's namespace when MAINLOOP_EXECUTOR_TOOLBOX_ENABLED is true"))
		}
		if len(e.ToolboxImage) > 300 || !toolboxImageRE.MatchString(e.ToolboxImage) {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_TOOLBOX_IMAGE must be an image reference pinned by digest (name@sha256:...) when MAINLOOP_EXECUTOR_TOOLBOX_ENABLED is true"))
		}
		if !dnsLabel.MatchString(e.ToolboxNamespace) || e.ToolboxNamespace == e.Namespace {
			errs = append(errs, errors.New("MAINLOOP_EXECUTOR_TOOLBOX_NAMESPACE must be a namespace other than the executor's"))
		}
		if e.ToolboxProxyImage = strings.TrimSpace(e.ToolboxProxyImage); e.ToolboxProxyImage != "" {
			if !e.Kubernetes {
				errs = append(errs, errors.New("MAINLOOP_EXECUTOR_TOOLBOX_PROXY_IMAGE needs MAINLOOP_EXECUTOR_KUBERNETES_ENABLED"))
			}
			if len(e.ToolboxProxyImage) > 300 || !toolboxImageRE.MatchString(e.ToolboxProxyImage) {
				errs = append(errs, errors.New("MAINLOOP_EXECUTOR_TOOLBOX_PROXY_IMAGE must be an image reference pinned by digest (name@sha256:...)"))
			}
		}
		var gerrs []error
		e.ToolboxGuardedItems, gerrs = parseGuardedItems("MAINLOOP_EXECUTOR_TOOLBOX_GUARDED_ITEMS", e.ToolboxGuardedItemList)
		errs = append(errs, gerrs...)
		for _, s := range strings.Split(e.ToolboxPullSecrets, ",") {
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			if !dnsLabel.MatchString(s) {
				errs = append(errs, fmt.Errorf("MAINLOOP_EXECUTOR_TOOLBOX_PULL_SECRETS: %q is not a Secret name", s))
				continue
			}
			e.ToolboxPullSecretSet = append(e.ToolboxPullSecretSet, s)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return e, nil
}

// SSHHost is one host command.ssh may reach.
type SSHHost struct {
	Name    string
	Address netip.AddrPort
}

func parseSSHHosts(list string) ([]SSHHost, error) {
	var hosts []SSHHost
	var errs []error
	for _, h := range strings.Split(list, ",") {
		if h = strings.TrimSpace(h); h == "" {
			continue
		}
		name, addr, ok := strings.Cut(h, "=")
		ap, err := netip.ParseAddrPort(strings.TrimSpace(addr))
		switch {
		case !ok || !dnsLabel.MatchString(strings.TrimSpace(name)):
			errs = append(errs, fmt.Errorf("MAINLOOP_EXECUTOR_SSH_HOSTS: %q is not name=address:port", h))
		case err != nil || ap.Port() == 0 || ap.Addr().Zone() != "":
			errs = append(errs, fmt.Errorf("MAINLOOP_EXECUTOR_SSH_HOSTS: %q: the address is an IP address and a port", h))
		case slices.ContainsFunc(hosts, func(o SSHHost) bool { return o.Name == strings.TrimSpace(name) }):
			errs = append(errs, fmt.Errorf("MAINLOOP_EXECUTOR_SSH_HOSTS: %q is named twice", strings.TrimSpace(name)))
		default:
			hosts = append(hosts, SSHHost{Name: strings.TrimSpace(name), Address: ap})
		}
	}
	if len(hosts) == 0 && len(errs) == 0 {
		errs = append(errs, errors.New("MAINLOOP_EXECUTOR_SSH_HOSTS must name a host when MAINLOOP_EXECUTOR_SSH_ENABLED is true"))
	}
	return hosts, errors.Join(errs...)
}

// ExecKubeProxy is `mainloop exec-kube-proxy`'s settings (the sidecar of a command.exec run with
// cluster reach): where the run's credential is mounted, where the kubeconfig goes, and the
// namespaces no request may touch.
type ExecKubeProxy struct {
	Creds       string   `env:"MAINLOOP_EXEC_KUBE_CREDS" envDefault:"/run/exec-kube"`
	Out         string   `env:"MAINLOOP_EXEC_KUBE_OUT" envDefault:"/run/kube"`
	ProtectList string   `env:"MAINLOOP_EXEC_KUBE_PROTECT"`
	Protect     []string `env:"-"`
	// DataList are the namespaces whose Postgres and volumes no request touches, beside `mainloop`.
	DataList string   `env:"MAINLOOP_EXEC_KUBE_DATA"`
	Data     []string `env:"-"`
}

// LoadExecKubeProxy reads and validates the sidecar's settings from the process environment.
func LoadExecKubeProxy() (*ExecKubeProxy, error) { return ParseExecKubeProxy(nil) }

// ParseExecKubeProxy reads the given variables; a nil map means the process environment.
func ParseExecKubeProxy(vars map[string]string) (*ExecKubeProxy, error) {
	p := &ExecKubeProxy{}
	opts := env.Options{Environment: vars}
	if vars == nil {
		opts.Environment = environ()
	}
	if err := env.ParseWithOptions(p, opts); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var errs []error
	for _, ns := range strings.Split(p.ProtectList, ",") {
		if ns = strings.TrimSpace(ns); ns == "" {
			continue
		}
		if !dnsLabel.MatchString(ns) {
			errs = append(errs, fmt.Errorf("MAINLOOP_EXEC_KUBE_PROTECT: %q is not a namespace name", ns))
			continue
		}
		p.Protect = append(p.Protect, ns)
	}
	var derrs []error
	p.Data, derrs = parseNamespaces("MAINLOOP_EXEC_KUBE_DATA", p.DataList)
	errs = append(errs, derrs...)
	if len(p.Protect) == 0 {
		errs = append(errs, errors.New("MAINLOOP_EXEC_KUBE_PROTECT must name the executor's and the toolbox's namespaces"))
	}
	if !filepath.IsAbs(p.Creds) || !filepath.IsAbs(p.Out) {
		errs = append(errs, errors.New("MAINLOOP_EXEC_KUBE_CREDS and MAINLOOP_EXEC_KUBE_OUT must be absolute paths"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return p, nil
}
