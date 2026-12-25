package reconciler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fredrir/infra/internal/objectstore"
	"github.com/fredrir/infra/internal/platformops"
	"github.com/fredrir/infra/internal/process"
	"github.com/fredrir/infra/internal/reconcile"
)

const (
	applyDeadline = 2 * time.Hour
	leaseWait     = "11m"
)

var applyTools = []string{"flux", "gh", "kubectl", "tofu", "helm", "actionlint", "uv", "cosign"}

type Applier struct {
	Config      ApplyConfig
	Credentials string
	Identity    string
	Execute     func(context.Context, process.Options) (process.Result, error)
	HTTP        *http.Client
	Now         func() time.Time
	Log         io.Writer
	LockPoll    time.Duration
}

type applyRun struct {
	Run
}

type stageFailure struct {
	stage    string
	err      error
	terminal bool
}

func (a Applier) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a Applier) remote() executor {
	return executor{execute: a.Execute, env: append([]string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8"}, hardenedGit...)}
}

func (a Applier) Pending(ctx context.Context) (Decision, error) {
	ledger, err := loadLedger(a.Config.State)
	if err != nil {
		return Decision{}, err
	}
	requests, invalid := readRequests(a.Config.Shared, a.now())
	tip, err := a.remote().remoteMain(ctx, a.Config.Repository)
	return decide(ledger, tip, requests, invalid, a.now()), err
}

func (a Applier) Apply(ctx context.Context) error {
	log := &runLog{stream: a.Log}
	credentials, credentialErr := ConsumeCredentials(a.Credentials, ApplyCredentials)
	release, err := acquireHostLock(ctx, a.Config.Shared, cmp.Or(a.LockPoll, lockPoll))
	if err != nil {
		return errors.Join(credentialErr, err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, applyDeadline)
	defer cancel()
	ledger, err := loadLedger(a.Config.State)
	if err != nil {
		return errors.Join(credentialErr, err)
	}
	requests, invalid := readRequests(a.Config.Shared, a.now())
	tip, tipErr := a.remote().remoteMain(ctx, a.Config.Repository)
	if tipErr != nil {
		fmt.Fprintln(log, tipErr)
	}
	decision := decide(ledger, tip, requests, invalid, a.now())
	if !decision.Run {
		return credentialErr
	}
	var quarantined error
	if len(decision.Quarantine) > 0 {
		ledger = ledger.quarantine(decision.Quarantine)
		for _, kind := range slices.Sorted(maps.Keys(decision.Quarantine)) {
			quarantined = errors.Join(quarantined, fmt.Errorf("quarantined %s: %s", decision.Quarantine[kind].Fingerprint[:12], decision.Quarantine[kind].Reason))
		}
		if a.Log != nil {
			fmt.Fprintln(a.Log, quarantined)
		}
		if err := saveLedger(a.Config.State, ledger); err != nil {
			return errors.Join(credentialErr, quarantined, err)
		}
		if err := a.heartbeat(ctx, credentials, quarantined); err != nil && a.Log != nil {
			fmt.Fprintln(a.Log, err)
		}
	}
	fmt.Fprintf(log, "Reconciling: %s\n", decision.Reason)
	if !decision.Apply {
		if quarantined != nil && a.now().Sub(ledger.Checked) < readinessInterval {
			return errors.Join(credentialErr, quarantined)
		}
		ledger.Checked, ledger.Consumed = a.now(), decision.Consumed
		failure := errors.Join(ledger.failure(), credentialErr, a.readiness(ctx, credentials))
		return errors.Join(quarantined, failure, saveLedger(a.Config.State, ledger), a.heartbeat(ctx, credentials, failure))
	}
	started := ledger.begin(decision, tip, a.now())
	if err := saveLedger(a.Config.State, started); err != nil {
		return errors.Join(credentialErr, err)
	}
	run := &applyRun{Run: Run{Kind: "apply", Revision: tip, Started: started.Started, Stage: "credentials", Outcome: reconcile.OutcomeFailed, Reason: decision.Reason, Full: decision.Full}}
	var failure *stageFailure
	ignored := false
	if credentialErr != nil {
		failure = &stageFailure{stage: "credentials", err: credentialErr}
	} else {
		ignored, failure = a.reconcile(ctx, credentials, decision, ledger, run, log)
	}
	if ignored {
		ledger.Revision, ledger.Checked, ledger.Consumed = run.Revision, a.now(), decision.Consumed
		fmt.Fprintf(log, "Only push-ignored paths changed up to %s\n", run.Revision)
		return errors.Join(quarantined, saveLedger(a.Config.State, ledger))
	}
	if failure != nil {
		run.Stage, run.Error, run.Outcome = failure.stage, failure.err.Error(), OutcomeRetry
		if failure.terminal {
			run.Outcome = reconcile.OutcomeFailed
		}
		fmt.Fprintf(log, "%s failed: %v\n", failure.stage, failure.err)
	}
	return errors.Join(quarantined, a.finish(ctx, credentials, started, run, log))
}

func (a Applier) reconcile(ctx context.Context, credentials Credentials, decision Decision, ledger Ledger, run *applyRun, log *runLog) (bool, *stageFailure) {
	transient := func(stage string, err error) (bool, *stageFailure) {
		return false, &stageFailure{stage: stage, err: err}
	}
	terminal := func(stage string, err error) (bool, *stageFailure) {
		return false, &stageFailure{stage: stage, err: err, terminal: true}
	}
	current, cleanup, err := openSession(filepath.Join(a.Config.State, "runs"), a.Credentials, a.Execute, log, true)
	if err != nil {
		return transient("checkout", err)
	}
	defer func() {
		if removeErr := cleanup(); removeErr != nil {
			fmt.Fprintf(log, "remove run directory: %v\n", removeErr)
		}
	}()
	commands, source, work := current.commands, current.source, current.work
	revision, err := commands.checkoutMain(ctx, source, a.Config.Repository)
	if err != nil {
		return transient("checkout", err)
	}
	run.Revision = revision
	if decision.Advanced && !decision.Full && ledger.settled() && ledger.Revision != "" {
		if ignored, err := commands.onlyIgnored(ctx, source, ledger.Revision, revision); err != nil {
			fmt.Fprintf(log, "compare with %s: %v\n", ledger.Revision, err)
		} else if ignored {
			return true, nil
		}
	}
	fmt.Fprintf(log, "Reconciling %s at %s\n", reviewedBranch, revision)
	recorded, err := a.state(credentials).Read(ctx)
	if err != nil {
		return transient("state", err)
	}
	base := recorded.Applied
	engine := filepath.Join(work, "infra")
	if err := commands.buildEngine(ctx, work, a.Config.Cache, source, engine); err != nil {
		return transient("build", err)
	}
	if err := commands.installTools(ctx, engine, work, a.Config.Cache, applyTools); err != nil {
		return transient("tools", err)
	}
	if err := current.pythonEnvironment(ctx, a.Config.Cache); err != nil {
		return transient("tools", err)
	}
	plugins, err := pluginCache(a.Config.Cache, source)
	if err != nil {
		return transient("tools", err)
	}
	if _, err := commands.run(ctx, source, []string{"TF_PLUGIN_CACHE_DIR=" + plugins}, engine, "ci", "prepare-validation", "--before="+base); err != nil {
		return transient("validate", fmt.Errorf("ci prepare-validation: %w", err))
	}
	if result, err := commands.run(ctx, source, []string{"TF_PLUGIN_CACHE_DIR=" + plugins}, engine, "ci", "validate", "--before="+base); err != nil {
		if result.ExitCode > 0 {
			return terminal("validate", fmt.Errorf("ci validate: %w", err))
		}
		return transient("validate", fmt.Errorf("ci validate: %w", err))
	}
	hosts, err := a.hostsSelected(ctx, commands, engine, source, credentials, decision.Full)
	if err != nil {
		return transient("requirements", err)
	}
	environment, err := current.hostAccess(a.Identity, a.Config.KnownHosts)
	if err != nil {
		return transient("credentials", err)
	}
	var token string
	if hosts {
		minted, revoke, err := runnerFleetToken(ctx, a.Config.Runner, []byte(credentials[RunnerAppKey]), source, "write")
		if err != nil {
			return transient("credentials", err)
		}
		defer func() {
			if revokeErr := revoke(context.WithoutCancel(ctx)); revokeErr != nil {
				fmt.Fprintf(log, "revoke runner token: %v\n", revokeErr)
			}
		}()
		token = minted
	}
	kubeconfig, err := current.kubeconfig(a.Config.Kubernetes, "infrastructure-apply", credentials[KubernetesToken])
	if err != nil {
		return transient("credentials", err)
	}
	key := filepath.Join(current.secrets, "publisher.pem")
	if err := os.WriteFile(key, []byte(credentials[PublisherAppKey]+"\n"), 0o600); err != nil {
		return transient("credentials", err)
	}
	status := filepath.Join(work, "status.json")
	arguments := []string{"reconcile", "apply", "--root=" + source, "--state-bucket=" + a.Config.Bucket, "--state-prefix=" + a.Config.Prefix, "--wait=" + leaseWait, "--report=" + status}
	if decision.Full {
		arguments = append(arguments, "--full")
	}
	environment = append(append(append(credentials.engineEnvironment(a.Config.Site, kubeconfig, token), environment...), current.secretEnvironment()...), "PUBLISHER_APP_PRIVATE_KEY_FILE="+key, "INFRA_RECONCILE_TAILNET=true", "TF_PLUGIN_CACHE_DIR="+plugins)
	result, applyErr := commands.run(ctx, source, environment, engine, arguments...)
	if data, err := os.ReadFile(status); err == nil && json.Valid(data) {
		run.Status = data
	}
	switch {
	case applyErr == nil:
		run.Stage, run.Outcome = "apply", OutcomeApplied
		if run.status().Stage == "evaluated" {
			run.Outcome = OutcomeEvaluated
		}
	case result.ExitCode == exitRetry:
		run.Stage, run.Outcome = "apply", OutcomeDeferred
		if tip, err := a.remote().remoteMain(ctx, a.Config.Repository); err == nil && tip != revision {
			run.Outcome = OutcomeSuperseded
		}
	case result.ExitCode > 0:
		return terminal("apply", cmp.Or(errorText(run.status().Failure), applyErr))
	default:
		return transient("apply", applyErr)
	}
	return false, nil
}

func (a Applier) hostsSelected(ctx context.Context, commands executor, engine, source string, credentials Credentials, full bool) (bool, error) {
	quiet := commands
	quiet.log = nil
	arguments := []string{"reconcile", "requirements", "--root=" + source, "--state-bucket=" + a.Config.Bucket, "--state-prefix=" + a.Config.Prefix}
	if full {
		arguments = append(arguments, "--full")
	}
	result, err := quiet.run(ctx, source, credentials.stateEnvironment(a.Config.Site), engine, arguments...)
	if err != nil {
		return false, fmt.Errorf("reconcile requirements: %w: %s", err, strings.TrimSpace(string(result.Stderr)))
	}
	var selection reconcile.Selection
	if err := json.Unmarshal(result.Stdout, &selection); err != nil {
		return false, fmt.Errorf("reconcile requirements: %w", err)
	}
	return selection.Ansible || selection.Tooling, nil
}

func (a Applier) state(credentials Credentials) reconcile.S3Store {
	client := objectstore.Client{Endpoint: cmp.Or(a.Config.Endpoint, "https://s3."+a.Config.Region+".amazonaws.com"), Region: a.Config.Region, AccessKey: credentials[AWSAccessKeyID], SecretKey: credentials[AWSSecretAccessKey], HTTP: a.HTTP}
	return reconcile.S3Store{Client: &client, Bucket: a.Config.Bucket, Prefix: a.Config.Prefix}
}

func (a Applier) readiness(ctx context.Context, credentials Credentials) error {
	if _, err := a.state(credentials).Read(ctx); err != nil {
		return fmt.Errorf("state bucket: %w", err)
	}
	return nil
}

func (a Applier) finish(ctx context.Context, credentials Credentials, started Ledger, run *applyRun, log *runLog) error {
	run.Finished = a.now()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	readiness := a.readiness(ctx, credentials)
	fmt.Fprintf(log, "Reconciliation %s at stage %s\n", run.Outcome, run.Stage)
	ledger := started.end(*run, run.Finished)
	client := objectstore.Client{Endpoint: cmp.Or(a.Config.Endpoint, "https://s3."+a.Config.Region+".amazonaws.com"), Region: a.Config.Region, AccessKey: credentials[AWSAccessKeyID], SecretKey: credentials[AWSSecretAccessKey], HTTP: a.HTTP}
	uploadErr := Store{Client: client, Bucket: a.Config.Bucket, Prefix: a.Config.Prefix}.upload(ctx, run.Run, log.bytes())
	var heartbeatErr error
	if slices.Contains([]string{OutcomeApplied, OutcomeEvaluated, reconcile.OutcomeFailed, OutcomeRetry}, run.Outcome) || readiness != nil {
		heartbeatErr = a.heartbeat(ctx, credentials, errors.Join(ledger.failure(), readiness, uploadErr))
	}
	for _, problem := range []error{readiness, uploadErr, heartbeatErr} {
		if problem != nil && a.Log != nil {
			fmt.Fprintln(a.Log, strings.TrimSpace(problem.Error()))
		}
	}
	return errors.Join(ledger.failure(), saveLedger(a.Config.State, ledger), uploadErr, heartbeatErr)
}

func (a Applier) heartbeat(ctx context.Context, credentials Credentials, failure error) error {
	token := credentials[GatusToken]
	if token == "" {
		return errors.New("heartbeat not reported: Gatus token unavailable")
	}
	if failure != nil {
		failure = errors.New(truncate(failure.Error()))
	}
	return platformops.ReportHeartbeat(ctx, nil, a.Config.Gatus, a.Config.Heartbeat, token, failure)
}

func (r applyRun) status() reconcile.Status {
	var status reconcile.Status
	_ = json.Unmarshal(r.Status, &status)
	return status
}

func errorText(text string) error {
	if text == "" {
		return nil
	}
	return errors.New(text)
}

func (e executor) onlyIgnored(ctx context.Context, source, base, revision string) (bool, error) {
	if contained, err := e.ancestor(ctx, source, base, revision); err != nil || !contained {
		return false, err
	}
	changed, err := e.output(ctx, "", "git", "-C", source, "diff", "--name-only", "--no-renames", "-z", base, revision)
	if err != nil {
		return false, err
	}
	for path := range strings.SplitSeq(changed, "\x00") {
		if path != "" && !reconcile.PushIgnored(path) {
			return false, nil
		}
	}
	return true, nil
}
