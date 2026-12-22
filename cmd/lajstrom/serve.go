package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/lajstrom/lajstrom/internal/api"
	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/auth/dpop"
	"github.com/lajstrom/lajstrom/internal/config"
	"github.com/lajstrom/lajstrom/internal/facade"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/index/reindex"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/keys"
	"github.com/lajstrom/lajstrom/internal/metrics"
	"github.com/lajstrom/lajstrom/internal/policy"
	"github.com/lajstrom/lajstrom/internal/provider"
	_ "github.com/lajstrom/lajstrom/internal/provider/ecr"    // registers registries[].type ecr
	"github.com/lajstrom/lajstrom/internal/provider/generic"  // registers registries[].type generic; server.spoolBudget
	_ "github.com/lajstrom/lajstrom/internal/provider/harbor" // registers registries[].type harbor
	"github.com/lajstrom/lajstrom/internal/proxy"
	"github.com/lajstrom/lajstrom/internal/server"
	"github.com/lajstrom/lajstrom/internal/version"
)

// registryProbeTimeout bounds the capability probe of each registry at startup.
const registryProbeTimeout = 10 * time.Second

// drainSignals end serve and reindex with a drain: SIGINT, SIGTERM and SIGHUP, which closing the
// terminal or an SSH session sends (#720, #751).
var drainSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// newServeCmd returns serve: load and validate the configuration (in the root's
// PersistentPreRunE), warn of plain HTTP beyond loopback (warnPlainHTTP), read the credential
// files of the upstreams (loadUpstreams), open the index database and apply its pending
// migrations, load the master keys and read the one the index names to seal (serveMasters: one
// that the process does not hold stops serve here, but a data key of keys.masterKeyKMS that the
// KMS has not unwrapped yet, which unwrapLater asks for again), write this process's row of replicas, with
// the ids of its keys, and beat it (startReplica: on SQLite a live row of another replica stops
// serve here), create the repos of the configuration that the control plane does not have, build
// a provider for every registry and probe its capabilities, build the server and run it until
// SIGINT, SIGTERM or SIGHUP (the terminal closed) and the drain that follows (server.Run; a
// second signal stops the process at once), then stop the background work, delete the row and
// close the database. A server that cannot listen returns its error at once.
//
// Migrating on start takes the same lock as lajstrom migrate, so replicas that start together
// apply each migration once. Serve does not start on a schema that requires a newer binary, nor,
// on Postgres, apply a migration that would break the replicas serving on the schema before it
// (index.ApplyMigrations, docs/operations.md, Upgrades). The index is Deps.Index of the format plugins and /-/readyz pings
// it; the registries are Deps.Providers; the ingest pipeline over both, with ingest.claimTTL,
// is Deps.Ingest; the signing keys over the index and the master key (newSigner) are
// Deps.Signer. The bearer-token key is loaded or made right after (newTokenKeys), before the
// server listens, so that a server that cannot load it fails at start (ADR 0010). The repo
// service over the index (api.Repos) runs the config bootstrap before the server listens, and
// serves /api/v1. While no admin exists, the token of auth.bootstrap.tokenFile is made valid
// next (auth.Bootstrap.Arm); without one, a warning says how to make the first admin. The OCI facade over the index and the registries serves /v2/, issues and
// verifies the bearer tokens with that key, and hands the manifests of managed repos to the
// same pipeline; server.maxManifestSize bounds them. The authenticator over the index's users
// reads the HTTP Basic credentials of every request. The RBAC evaluator over the index's
// bindings (auth.RBAC, with auth.anonymousRead) decides on the frontends, at /v2/token, on /v2
// without a bearer and on /api/v1; there is no mode without it (docs/spec/rbac.md §3). The core
// of proxy repos over the index, the pipeline and the upstreams is Deps.Proxy; a proxy repo whose
// upstream is not configured is logged at error, and its expired negative entries are swept
// every minute (ADR 0013).
// serveMigrations applies the pending migrations of the index at the start of serve and logs
// what it did. On SQLite this process is the only replica, so no binary of the schema before the
// run is serving on it: a breaking migration is safe to apply.
func serveMigrations(ctx context.Context, st store, db config.Database, log *slog.Logger) error {
	mig, err := st.ApplyMigrations(ctx, index.MigrateOptions{Breaking: db.Driver == index.DialectSQLite, Log: log})
	if err != nil {
		return migrationHint(inFile(db, err))
	}
	log.Info("index migrations applied under the migration lock",
		"database.driver", db.Driver, "applied", mig.Applied, "schema", mig.Version)
	if mig.Version > mig.Known {
		log.Warn("the index schema is newer than this binary, and compatible with it",
			"schema", mig.Version, "known", mig.Known)
	}
	return nil
}

func newServeCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:         "serve",
		Short:       "Run the HTTP server",
		Args:        cobra.NoArgs,
		Annotations: needsConfig,
		// auth.localPasswords false and auth.admin.requireMFA need auth.oidc.issuer, before
		// anything starts.
		PreRunE: func(*cobra.Command, []string) error { return checkAuthModes(a.cfg.Auth, a.log) },
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			ctx, stop := signal.NotifyContext(cmd.Context(), drainSignals...)
			defer stop()
			// The first signal starts the drain; a second one stops the process at once.
			context.AfterFunc(ctx, stop)

			c, v := a.cfg, version.Get()
			metrics.SetBuild(v.Version, v.Commit)
			a.log.Info("starting lajstrom",
				"version", v.Version,
				"commit", v.Commit,
				"config", a.configPath,
				"database.driver", c.Database.Driver,
				databaseFile(c.Database),
				"registries", len(c.Registries),
				"repos", len(c.Repos),
			)
			warnPlainHTTP(c.Server, a.log)
			upstreams, ociUpstreams, err := loadUpstreams(c, format.Lookup, a.log)
			if err != nil {
				return err
			}
			st, err := openStore(ctx, c.Database)
			if err != nil {
				return err
			}
			a.observeAudit(st)
			defer func() { err = errors.Join(err, st.Close()) }()
			if err := serveMigrations(ctx, st, c.Database, a.log); err != nil {
				return err
			}
			ms, rep, pending, err := a.serveKeys(ctx, st, c.Database.File())
			if err != nil {
				return err
			}
			// After the background work has ended, before the index closes.
			defer rep.Stop(context.WithoutCancel(ctx))
			encryption, err := bootstrapRepos(ctx, a, c, st, ms.m)
			if err != nil {
				return err
			}
			// the login.block rows of the throttles of failed logins and of wrong bootstrap tokens,
			// at most auth.BlockRows a minute on this replica (docs/spec/rbac.md §5)
			blocks := &auth.Blocks{Index: st, Log: a.log}
			boot := &auth.Bootstrap{Index: st, Users: &auth.Users{Index: st, Log: a.log, PasswordPolicy: passwordPolicyOf(c.Auth)},
				TTL: c.Auth.Bootstrap.TTL, Log: a.log,
				Blocks: blocks, PasswordsOff: !c.Auth.LocalPasswords, AdminMFA: c.Auth.Admin.RequireMFA}
			if err := boot.Arm(ctx, c.Auth.Bootstrap.TokenFile); err != nil {
				return err
			}
			signer, err := newSigner(ctx, c, ms, a.lookupEnv, st, a.log)
			if err != nil {
				return err
			}
			tokens, err := newTokenKeys(ctx, c, ms, st, a.log)
			if err != nil {
				return err
			}

			generic.SetSpoolBudget(c.Server.SpoolBudget)
			providers, err := provider.NewSet(c.Registries, a.log)
			if err != nil {
				return err
			}
			probeRegistries(ctx, providers, a.log)
			health := newRegistryHealth(providers, a.log)
			health.Ping(ctx)
			go health.Run(ctx)
			pkey, trust, err := serveTrust(ctx, c, st, signer, a.log)
			if err != nil {
				return err
			}
			decider := policy.New(policy.Options{Index: st, Order: versionOrder(lookupIn(servedPlugins(c.Server.ExternalURL, nil))),
				Origin: requestOrigin, Log: a.log, Trust: trust})
			pipe := ingest.New(ingest.Options{Providers: providers, Index: st, Log: a.log, ClaimTTL: c.Ingest.ClaimTTL,
				VisibilityTimeout: c.Ingest.VisibilityTimeout, Trust: trust, MaxAttachmentSize: c.Attachments.MaxBlobSize,
				Webhooks: newOutbox(c), Policy: decider, Encryption: asEncryption(encryption)})
			runs := &backgroundReindex{ctx: ctx, log: a.log, w: reindex.New(reindex.Options{Index: st, Providers: providers,
				Inspector: pipe, Repairer: pipe, Attacher: pipe, Log: a.log, ClaimTTL: c.Ingest.ClaimTTL, GraceAge: c.Reconcile.GraceAge,
				Keys: asKeyChecker(encryption)})}
			// Before the index closes: a run the shutdown cancels finishes as failed. stop ends the
			// background work first, also when serve returns without a signal, because the listener
			// cannot bind or the server cannot be built: else the wait would never end, and serve
			// would hang without printing its error (#372).
			defer func() { stop(); runs.wg.Wait() }()
			if every := c.Reconcile.Interval; every > 0 {
				a.log.Info("reconcile loop on: a reindex of every repo with prune", "interval", every.String())
				runs.wg.Go(func() { runs.w.Reconcile(ctx, every) })
			} else {
				a.log.Info("reconcile loop off (reconcile.interval is 0)")
			}
			runs.wg.Go(func() { expireSessions(ctx, pipe, a.log, sessionExpiryInterval) })
			runs.wg.Go(func() { pruneLayerTOCs(ctx, st, a.log, tocPruneInterval, c.Browse.TOCTTL) })
			runs.wg.Go(func() { fillSummaries(ctx, st, a.log, summaryBatch) })
			runs.wg.Go(func() { rep.Run(ctx) })
			runs.wg.Go(func() { unwrapLater(ctx, a.log, ms.m, pending) }) // the data keys that did not open at the start
			startWebhooks(ctx, c, ms.m, st, rep.row.ID, &runs.wg, a.log)
			if err := checkProxyRepos(ctx, st, upstreams, ociUpstreams, a.log); err != nil {
				return err
			}
			// The fetches of proxy repos outlive their requests. They end when the listener closes,
			// after server.shutdownDelay, not at the signal: a request of the delay may need one.
			fetches, endFetches := context.WithCancel(context.WithoutCancel(ctx))
			defer endFetches()
			proxyCore := proxy.New(proxy.Options{Index: st, Ingest: pipe, Providers: providers, Upstreams: upstreams,
				Plugins: lookupIn(servedPlugins(c.Server.ExternalURL, nil)), ExternalURL: c.Server.ExternalURL, Context: fetches, Log: a.log,
				OCIUpstreams: ociUpstreams, Mirror: pipe, MaxManifestSize: c.Server.MaxManifestSize, Policy: decider,
				Lifted: liftedBy(pipe, pkey)})
			runs.wg.Go(func() { sweepProxyMeta(ctx, proxyCore, a.log, proxySweepInterval) })
			authz := auth.NewRBAC(auth.RBACOptions{Index: st, AnonymousRead: c.Auth.AnonymousRead, Log: a.log,
				AdminMFA: c.Auth.Admin.RequireMFA})
			deps := format.Deps{Index: st, Providers: providers, Auth: authz, Ingest: pipe, Signer: signer, Sessions: pipe,
				Proxy: proxyCore, Policy: decider, Encryption: asEncryption(encryption)}
			a.log.Info("authorization by the bindings of the index (RBAC)", "auth.anonymousRead", c.Auth.AnonymousRead)
			warnBeyondMaxTTL(ctx, c.Auth, st, a.log)
			warnAdminMFA(ctx, c.Auth, st, a.log)
			warnApprovers(ctx, c.Auth, st, a.log)
			startRequirements(ctx, st, trust, a.log)
			v2 := facade.New(facade.Options{Index: st, Providers: providers, Auth: authz, Ingest: pipe,
				Tokens: tokens, ExternalURL: c.Server.ExternalURL, MaxManifestSize: c.Server.MaxManifestSize,
				MaxCreatedAhead: c.Server.MaxCreatedAhead, MaxCreatedBehind: c.Server.MaxCreatedBehind, Log: a.log,
				UploadSessionsPerRepo: c.Server.UploadSessions.PerRepo, UploadSessionsPerPrincipal: c.Server.UploadSessions.PerPrincipal,
				VisibilityTimeout: c.Ingest.VisibilityTimeout, OCIProxy: proxyCore, Policy: decider, Encryption: asEncryption(encryption)})
			// auth.login.idleTimeout (docs/spec/rbac.md §10, #1277): the authenticator refuses an idle
			// sign-in, the server revokes it with its audit row, /api/v1/info answers the bound.
			// auth.disableInactiveUsersAfter (rbac.md §1, #1283): users disables the inactive.
			// auth.oidc.mfa (rbac.md §10, #1276): what a second factor of a web UI's sign-in is.
			users := usersOf(c, st, a.log)
			authn := auth.NewAuthenticator(auth.Options{Index: st, Log: a.log, IdleTimeout: c.Auth.Login.IdleTimeout, Users: users, Blocks: blocks,
				PasswordsOff: !c.Auth.LocalPasswords, Lockout: lockoutOf(c.Auth),
				MFA: auth.MFA{AMR: c.Auth.OIDC.MFA.AMR, ACR: c.Auth.OIDC.MFA.ACR}})
			warnInactiveUsers(ctx, users, a.log)
			// The proofs of a web UI's token (docs/spec/rbac.md §10), used once through the index.
			proofs := &dpop.Verifier{ExternalURL: c.Server.ExternalURL, Replays: st, Log: a.log}
			repos := newRepos(c, st, a.log, setCapabilities(providers))
			repos.Encryption = encryption != nil
			repos.Trust = trust
			edge, err := edgeInputs(c, st, tokens, ms.m, a.log)
			if err != nil {
				return err
			}
			runs.wg.Go(func() { warnRefreshGrant(ctx, c.Auth.OIDC, edge.idp, a.log) })
			// auth.oidc.refresh.interval (docs/spec/rbac.md §8, #1282): the refresh of the OIDC logins on
			// this replica, or, off, the refresh tokens deleted
			startRefresh(ctx, c, st, edge.idp, ms.m, rep.row.ID, &runs.wg, a.log)

			plugins := withArchiveTokens(servedPlugins(c.Server.ExternalURL, accounts{authn, &auth.Tokens{Index: st, Log: a.log}}),
				newArchiveTokens(tokens, c.Server.ExternalURL, a.log))
			info := api.ServerInfo{ExternalURL: c.Server.ExternalURL, AnonymousRead: c.Auth.AnonymousRead, Formats: api.FormatsOf(plugins),
				OIDC: edge.login != nil, PasswordsOff: !c.Auth.LocalPasswords, AdminMFA: c.Auth.Admin.RequireMFA,
				RequireReason: c.Auth.RequireReason, Approval: c.Auth.Approval}
			ciPolicies := newCIPolicies(c, st)
			// the authentication that the server leaves to POST /api/v1/users/{user}/password, whose
			// body decides whether it takes one (docs/spec/rbac.md §1, A user's own password)
			var srv *server.Server
			authenticate := func(w http.ResponseWriter, r *http.Request) (*http.Request, bool) { return srv.Authenticate(w, r) }
			mgmt := api.New(api.Options{Repos: repos, Auth: authz, Reindex: runs, Deleter: pipe, Prefetcher: proxyCore, Journal: pipe,
				Bootstrap: boot, Info: info, Log: a.log, Webhooks: newWebhookService(c, st, ms.m, rep.row.ID, a.log),
				ServiceTokenMaxLifetime: c.Auth.ServiceAccounts.MaxTokenTTL, DeployTokenMaxLifetime: c.Auth.DeployTokens.MaxTTL,
				ServiceDisableWithOwner: c.Auth.ServiceAccounts.OnOwnerDisabled == config.OwnerDisable,
				InactiveUsersAfter:      c.Auth.DisableInactiveUsersAfter,
				PasswordsOff:            !c.Auth.LocalPasswords,
				Lockout:                 lockoutOf(c.Auth),
				PasswordPolicy:          passwordPolicyOf(c.Auth),
				Authenticate:            authenticate,
				Passwords:               authn, LoginLifetime: c.Auth.Login.TokenLifetime, LoginIdle: c.Auth.Login.IdleTimeout,
				Handoffs: handoffsOf(edge), DPoP: proofs,
				Registries: registryReport{cfgs: c.Registries, providers: providers, health: health, replica: rep.row.ID},
				Providers:  providers, MaxManifestSize: c.Server.MaxManifestSize, Policy: decider,
				BrowseLimits: archive.Limits{MaxUnpacked: c.Browse.MaxUnpacked, MaxRatio: c.Browse.MaxRatio, MaxEntries: c.Browse.MaxEntries,
					MaxHeader: c.Browse.MaxHeader}, BrowsePasses: c.Browse.Passes, BrowseMemory: c.Browse.Memory, BrowseSyncSize: c.Browse.SyncSize,
				Encryption: asEncryption(encryption),
				Rules:      newRules(c, st, a.log), Verdicter: pipe, PolicyKey: apiPolicyKey(pkey), Locate: locateIn(lookupIn(plugins)),
				CIPolicies: ciPolicies, RequireReason: c.Auth.RequireReason, SecondAdmin: c.Auth.Approval == config.ApprovalSecondAdmin,
				Access: accessConfigOf(c)})
			startDenylist(ctx, c, st, providers, pkey, locateIn(lookupIn(plugins)), &runs.wg, a.log)
			runs.wg.Go(func() { ciPolicies.RunExpiry(ctx, a.log) }) // the expiry of the CI trust policies of the API, on each replica
			// the expiry of the requests for a second admin, on each replica, whatever auth.approval says: the requests made
			// under second-admin still expire under none (docs/spec/rbac.md §13), each with its approval.expired event,
			// written by the replica whose mark wins (#1336)
			runs.wg.Go(func() { (&auth.Approvals{Index: st, Webhooks: newOutbox(c), Log: a.log}).RunExpiry(ctx, a.log) })
			srv, err = server.New(server.Options{
				Listen:           c.Server.Listen,
				ExternalURL:      c.Server.ExternalURL,
				TLSCertFile:      c.Server.TLS.CertFile,
				TLSKeyFile:       c.Server.TLS.KeyFile,
				ShutdownTimeout:  c.Server.ShutdownTimeout,
				ShutdownDelay:    c.Server.ShutdownDelay,
				OnShutdown:       endFetches,
				Log:              a.log,
				Plugins:          plugins,
				Deps:             deps,
				Ready:            ready(a.log, c.Database.Driver, st, health, rep),
				API:              mgmt,
				Facade:           v2,
				OIDC:             edge.login,
				Authenticator:    authn,
				DPoP:             proofs,
				IdleRevoker:      &auth.Tokens{Index: st, Log: a.log},
				MetricsListen:    c.Server.MetricsListen,
				Pprof:            c.Server.Pprof,
				StallTimeout:     c.Server.StallTimeout,
				MaxUploads:       c.Server.MaxConcurrentUploads,
				TrustedProxies:   edge.proxies,
				ClientCerts:      edge.certs,
				Kubernetes:       edge.kubernetes,
				CI:               edge.ci,
				CIExchange:       edge.exchange,
				ClientCertHeader: c.Auth.ClientCertificates.ForwardedHeader,
				FQDNDomain:       c.Server.FQDN.Domain,
				CORSOrigins:      c.Server.CORSOrigins,
			})
			if err != nil {
				return err
			}
			return srv.Run(ctx)
		},
	}
}

// serveKeys reads the master keys of serve and the one the index names to seal (serveMasters),
// before the replicas row, a seal or the listener (docs/spec/index-schema.md, The master key and
// its replacement), logs them, refuses auth.oidc.refresh.interval without one (checkRefreshKey),
// then writes the row of this process with their ids (startReplica; file is the SQLite file, ""
// for none). It returns the data keys of keys.masterKeyKMS that did not open at the start, for
// unwrapLater.
func (a *app) serveKeys(ctx context.Context, st store, file string) (masters, *replica, []dataKey, error) {
	ms, pending, err := a.serveMasters(ctx, st)
	if err != nil {
		return masters{}, nil, nil, err
	}
	if err := checkRefreshKey(a.cfg.Auth.OIDC, ms.m); err != nil {
		return masters{}, nil, nil, err
	}
	logMasters(a.log, ms.m)
	rep, err := startReplica(ctx, st, a.log, time.Now, file, ms.m)
	return ms, rep, pending, err
}

// serveMasters is holdMasters for serve, which does not wait for the KMS (docs/spec/index-schema.md,
// A master key in a KMS, #1388): an entry of keys.masterKeyKMS whose row is missing or under
// another KMS key stops it, but a data key that the KMS does not unwrap at the start
// (unwrapAtStart) does not: serve starts, and while that key is the one that seals it seals
// nothing and is not ready. It returns those keys, which may open when asked again.
func (a *app) serveMasters(ctx context.Context, st store) (masters, []dataKey, error) {
	m, err := loadMasters(a.cfg.Keys, a.lookupEnv, a.log)
	if errors.Is(err, keys.ErrNoMasterKey) {
		return masters{none: err}, nil, nil
	}
	if err != nil {
		return masters{}, nil, err
	}
	ds, err := dataKeysOf(ctx, st, a.cfg.Keys.MasterKeyKMS, a.masterKMS())
	if err != nil {
		return masters{}, nil, err
	}
	errs := unwrapAtStart(ctx, m, ds)
	if err := sealingAtStart(ctx, st, m, hostName()); err != nil {
		return masters{}, nil, err
	}
	return masters{m: m}, unwrappedAtStart(ctx, a.log, m, ds, errs), nil
}

// bootstrapRepos makes the keys of encrypted repos under the master keys m (nil without a master
// key) and creates the repos of the configuration that the index does not have, which may be
// encrypted only with them.
// The repos are not checked against their registry's capabilities: the provider set is not built
// yet, and the probe logs a registry that takes no name of Lajstrom's at error. The API checks
// (#663). Then it records the configuration, config.change when it is not the one last recorded
// (configRecorder, docs/spec/rbac.md §5).
func bootstrapRepos(ctx context.Context, a *app, c *config.Config, st index.Store, m *keys.Master) (*keys.Encryption, error) {
	encryption, err := newEncryption(m, a.lookupEnv, st, a.log)
	if err != nil {
		return nil, err
	}
	repos := newRepos(c, st, a.log, nil)
	repos.Encryption = encryption != nil
	if repos.Trust, err = configTrust(c); err != nil {
		return nil, err
	}
	created, err := repos.Bootstrap(ctx, c.Repos)
	if err != nil {
		return nil, err
	}
	a.log.Info("repos of the configuration bootstrapped", "configured", len(c.Repos), "created", created)
	cr := configRecorder{st: st, host: hostName(), release: version.Get().Version, now: time.Now, log: a.log}
	if err := cr.recordConfig(ctx, c); err != nil {
		return nil, err
	}
	return encryption, nil
}

// asKeyChecker is e as a reindex.KeyChecker: nil when there is none.
func asKeyChecker(e *keys.Encryption) reindex.KeyChecker {
	if e == nil {
		return nil
	}
	return e
}

// asEncryption is e as a format.Encryption: nil, not an interface holding a nil pointer, when
// there is none.
func asEncryption(e *keys.Encryption) format.Encryption {
	if e == nil {
		return nil
	}
	return e
}

// warnPlainHTTP warns when server.insecureHTTP is on and server.listen takes plain HTTP from
// beyond loopback (#746). It cannot refuse: a container listens on :8080 behind a port
// published on loopback.
func warnPlainHTTP(s config.Server, log *slog.Logger) {
	if s.PlainHTTPBeyondLoopback() {
		log.Warn("server.insecureHTTP serves plain HTTP beyond loopback: passwords in Basic auth cross the network "+
			"in clear text; listen on 127.0.0.1, or publish the port of a container on loopback only",
			"server.listen", s.Listen)
	}
}

// probeRegistries asks every registry for its capabilities, all at once and each for at most
// registryProbeTimeout; the providers log what they find. A registry that does not answer is
// logged at error and serve starts anyway: one backend down must not keep a replica from
// starting. Readiness reports the registries with issue #23.
func probeRegistries(ctx context.Context, providers provider.Map, log *slog.Logger) {
	var wg sync.WaitGroup
	for name, p := range providers {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, registryProbeTimeout)
			defer cancel()
			if _, err := p.Capabilities(ctx); err != nil {
				log.ErrorContext(ctx, "registry capabilities unknown; serving anyway", "registry", name, "error", err.Error())
			}
		})
	}
	wg.Wait()
}

// ready is the readiness check of serve (docs/spec/http-routing.md §5): the index database
// answers, no other replica serves on it when it is SQLite, this replica holds the master key the
// index names to seal, unwrapped when it is a data key of a KMS, this replica's clock is within
// clockFail of the database's, and every
// registry answered GET /v2/ within the last minute; one
// that refused the credentials is answered as such. A failure is logged with its cause and
// answered without it: /-/readyz is public, and a driver error can name hosts and users; the
// registry probe and the heartbeat of the replica log their own failures.
func ready(log *slog.Logger, driver string, st store, health *registryHealth, rep *replica) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := st.Ping(ctx); err != nil {
			log.WarnContext(ctx, "index database ping failed", "database.driver", driver, "error", err.Error())
			return errors.New("index database is unreachable")
		}
		if err := rep.Err(); err != nil {
			return err
		}
		if stale := health.Stale(); len(stale) > 0 {
			log.DebugContext(ctx, "not ready: registries without an answer for a minute", "registries", stale)
			if health.Refused(stale) {
				return errors.New("a registry has refused Lajstrom's credentials for a minute")
			}
			return errors.New("a registry has not answered for a minute")
		}
		return nil
	}
}

// backgroundReindex starts the runs of POST …/reindex (api.Reindexer) on the server's context,
// so that the shutdown cancels them, and lets serve wait for them before it closes the index.
type backgroundReindex struct {
	w   *reindex.Worker
	ctx context.Context
	log *slog.Logger
	wg  sync.WaitGroup
}

// Start takes the lock of the run's scope and runs it in the background.
func (b *backgroundReindex) Start(ctx context.Context, req reindex.Request) (*index.ReindexRun, error) {
	run, err := b.w.Start(ctx, req)
	if err != nil {
		return nil, err
	}
	b.wg.Go(func() {
		if _, err := b.w.Run(b.ctx, run, req); err != nil {
			b.log.ErrorContext(b.ctx, "reindex: a run started through the API failed", "run", run.ID, "error", err.Error())
		}
	})
	return run, nil
}

// warnBeyondMaxTTL logs at warn, at start, how many live tokens are beyond the bound of their
// kind in a (docs/spec/rbac.md §1, #1286): deploy tokens beyond auth.deployTokens.maxTTL and
// service accounts' tokens beyond auth.serviceAccounts.maxTokenTTL, made before the bound was set
// or lowered. Nothing when there are none; a count that fails is logged and refuses nothing.
func warnBeyondMaxTTL(ctx context.Context, a config.Auth, st index.Store, log *slog.Logger) {
	tokens := &auth.Tokens{Index: st, Log: log, DeployMaxLifetime: a.DeployTokens.MaxTTL, ServiceMaxLifetime: a.ServiceAccounts.MaxTokenTTL}
	deploy, service, err := tokens.CountBeyondMaxTTL(ctx)
	if err != nil {
		log.WarnContext(ctx, "live tokens beyond the bound of their kind not counted", "error", err.Error())
		return
	}
	const hint = "; replace them: GET /api/v1/tokens?live=true marks them beyondMaxTTL"
	if deploy > 0 {
		log.WarnContext(ctx, "live deploy tokens beyond auth.deployTokens.maxTTL, made before it"+hint,
			"count", deploy, "maxTTL", a.DeployTokens.MaxTTL.String())
	}
	if service > 0 {
		log.WarnContext(ctx, "live tokens of service accounts beyond auth.serviceAccounts.maxTokenTTL, made before it"+hint,
			"count", service, "maxTokenTTL", a.ServiceAccounts.MaxTokenTTL.String())
	}
}

// sessionExpiryInterval is how often serve marks the sessions whose time is up as expired.
const sessionExpiryInterval = time.Minute

// expireSessions marks the sessions whose time is up as expired every interval until ctx ends
// (ingest.Pipeline.ExpireSessions). The sessions do not depend on it, it keeps their rows true;
// a failure is logged and the next tick tries again. A tick that ctx ends logs nothing: the
// driver may answer a statement that ctx ended with ctx.Err() and no count even after it
// committed (modernc.org/sqlite does, #637), so the rows are right and the count is unknown.
// tocPruneInterval is how often each replica deletes the tables of contents of layers unused for
// browse.tocTTL (index-schema.md, layer_tocs).
const tocPruneInterval = time.Hour

// defaultTOCTTL is browse.tocTTL when the file leaves it out.
const defaultTOCTTL = 30 * 24 * time.Hour

// pruneLayerTOCs deletes, every interval, the rows of layer_tocs unused for ttl (defaultTOCTTL
// when 0): a cache the next GET builds again.
func pruneLayerTOCs(ctx context.Context, st index.Store, log *slog.Logger, interval, ttl time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pruneLayerTOCsOnce(ctx, st, log, ttl, time.Now())
	}
}

func pruneLayerTOCsOnce(ctx context.Context, st index.Store, log *slog.Logger, ttl time.Duration, now time.Time) {
	if ttl <= 0 {
		ttl = defaultTOCTTL
	}
	n, err := st.PruneLayerTOCs(ctx, now.Add(-ttl))
	switch {
	case err != nil && ctx.Err() == nil:
		log.WarnContext(ctx, "tables of contents of layers not pruned", "error", err.Error())
	case n > 0:
		log.InfoContext(ctx, "tables of contents of layers pruned: unused for browse.tocTTL", "count", n, "tocTTL", ttl.String())
	}
}

func expireSessions(ctx context.Context, pipe *ingest.Pipeline, log *slog.Logger, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n, err := pipe.ExpireSessions(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			log.WarnContext(ctx, "sessions not expired", "error", err.Error())
		case n > 0:
			log.InfoContext(ctx, "sessions expired: their files are dropped", "count", n)
		}
	}
}
