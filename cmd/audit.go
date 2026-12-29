package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/ryandam9/aws_explorer/internal/audit"
	"github.com/ryandam9/aws_explorer/internal/audittui"
	"github.com/ryandam9/aws_explorer/internal/engine"
	"github.com/ryandam9/aws_explorer/internal/findings"
	"github.com/ryandam9/aws_explorer/internal/output"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

// auditCategories lists the implemented finding categories. More join as the
// roadmap lands (security, messaging, …); --only validates against this.
var auditCategories = []string{"cost", "security", "iam", "messaging", "cloudtrail", "glue", "emr", "lambda"}

// auditExitFindings is the exit code when --fail-on is set and findings at or
// above the threshold exist (operational errors exit 1, clean runs 0), so CI
// can distinguish "found waste" from "audit broke".
const auditExitFindings = 2

var (
	auditOnly   []string
	auditTUI    bool
	auditFailOn string
	auditIgnore []string
)

var auditCmd = &cobra.Command{
	Use:   "audit",
	Short: "Scan the account for cost waste and security risks (findings linter)",
	Long: `Audit scans the configured regions and reports findings across several
categories — cost, security, IAM hygiene, messaging, CloudTrail, Glue, EMR and
Lambda (all run by default; --only narrows):

cost — unattached EBS volumes, gp2 volumes that could be gp3, unassociated
Elastic IPs, idle NAT gateways, load balancers with no healthy targets or no
traffic, stopped instances still paying for EBS storage, old unreferenced
snapshots and AMIs, and over-provisioned DynamoDB tables. Each cost finding
carries an approximate monthly cost, with a total at the bottom (us-east-1
on-demand list prices; order-of-magnitude, not a bill).

security — public S3 buckets and missing Public Access Blocks, buckets
without default encryption, unencrypted EBS volumes and regions without
EBS encryption-by-default, publicly shared EBS/RDS snapshots, publicly
accessible or unencrypted RDS instances, EC2 instances still allowing
IMDSv1, security groups opening sensitive ports (SSH, RDP, databases) to
the internet, Lambda function URLs with no auth, SQS/SNS policies that
allow everyone, and alarms stuck in INSUFFICIENT_DATA.

iam — account-global hygiene via the credential report and policy scan:
root access keys, console users without MFA, access keys older than 90
days or active-but-unused, roles unused for 90+ days, customer policies
granting */*, trust policies allowing any AWS principal, and policies
attached directly to users.

messaging — broken async plumbing: queues filling with no consumers,
redrive policies pointing at queues that no longer exist, dead-letter
queues with messages waiting, SNS subscriptions stuck unconfirmed, and
topics with zero subscriptions.

cloudtrail — account-global audit-trail posture: no multi-region trail
actively logging, trails without log file validation, logs not encrypted
with a customer KMS key, trails not delivering to CloudWatch Logs, and
trails that don't record all management events.

glue — data-integration health: jobs whose recent runs are all failing or
whose latest run failed, jobs that never run or have gone stale, DPU-hours
burned on failed runs, over-provisioned jobs, jobs without a security
configuration, and crawlers whose last crawl failed or that are stuck
running.

lambda — serverless health: functions on a deprecated runtime (updates
blocked) or one approaching deprecation, functions with no dead-letter
queue for failed async invocations, and functions stuck in a failed state.

Every finding carries a stable check ID (e.g. COST-EBS-001, SEC-S3-001,
IAM-KEY-001, MSG-SQS-001, CT-TRAIL-001, GLU-JOB-001, LAM-RUN-001).

For CI pipelines, --fail-on <severity> exits 2 when findings at or above the
threshold exist (0 below it, 1 on operational errors), --ignore suppresses
individual checks by ID, and -o sarif emits SARIF 2.1.0 for upload to GitHub
code scanning.

The audit is read-only and best-effort: a denied API call skips the affected
checks (reported on stderr) and never aborts the run. Traffic-based checks
(idle load balancers, DynamoDB utilization) additionally need
cloudwatch:GetMetricData and are skipped without it.`,
	Example: `  # Audit the configured regions
  aws_explorer audit

  # Audit every region, machine-readable
  aws_explorer audit --all-regions -o json

  # Explore interactively
  aws_explorer audit --all-regions --tui

  # Security category only
  aws_explorer audit --only security

  # IAM hygiene only (account-global; region flags don't matter)
  aws_explorer audit --only iam

  # Async plumbing only
  aws_explorer audit --only messaging

  # Glue job/crawler health only
  aws_explorer audit --only glue

  # Lambda runtime/health only
  aws_explorer audit --only lambda

  # CI gate: exit 2 if any warning-or-worse finding exists
  aws_explorer audit --fail-on warning --ignore COST-EBS-002,SEC-EC2-001

  # SARIF for GitHub code scanning
  aws_explorer audit -o sarif > audit.sarif`,
	// audit accepts one format beyond the global set (sarif), so it replaces
	// the root command's format validation with its own.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		// audit accepts one format beyond the global set (sarif), so it
		// validates the format itself, then runs the shared pre-flight auth
		// check (audit overrides the root command's PersistentPreRunE, so the
		// check has to be invoked here too — likewise the UI flags).
		applyUIFlags(cmd)
		if !strings.EqualFold(outputFormat, "sarif") {
			if err := output.ValidateFormat(outputFormat); err != nil {
				return err
			}
		}
		return preflightAuth(cmd)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := validateAuditCategories(auditOnly); err != nil {
			return err
		}
		ignore, err := parseIgnoreIDs(auditIgnore)
		if err != nil {
			return err
		}
		var failOn findings.Severity
		if auditFailOn != "" {
			if auditTUI {
				return fmt.Errorf("--fail-on is for scripting and cannot be combined with --tui")
			}
			if failOn, err = findings.ParseSeverity(auditFailOn); err != nil {
				return err
			}
		}

		applyGlobalAWSOverrides()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		eng, err := engine.NewEngine(ctx, AppConfig)
		if err != nil {
			return fmt.Errorf("failed to initialize engine: %w", err)
		}

		// Problems are summarized after the run (CLI) or shown in the errors
		// overlay (TUI); the raw log stream would only corrupt the screen.
		SilenceScanLogs()

		regions := eng.EffectiveRegions()
		timeout := time.Duration(AppConfig.App.TimeoutSeconds) * time.Second

		categories := auditOnly
		if len(categories) == 0 {
			categories = auditCategories
		}

		if auditTUI {
			ui.InitFromConfig(AppConfig.UI)
			ch := make(chan audit.CostChunk, 8)
			go audit.Stream(ctx, eng.AWSConfig, regions, categories, AppConfig.App.MaxConcurrency, timeout, ch)
			m := audittui.New(regions, AppConfig.AWS.AllRegions, dropIgnored(ch, ignore))
			p := tea.NewProgram(ui.WithWindowTitle(m), tea.WithContext(ctx))
			if _, err := p.Run(); err != nil {
				return fmt.Errorf("running audit TUI: %w", err)
			}
			return nil
		}

		fmt.Fprintf(os.Stderr, "Auditing %d region(s) for %s…\n", len(regions), strings.Join(categories, " + "))
		fs, errs := audit.Run(ctx, eng.AWSConfig, regions, categories, AppConfig.App.MaxConcurrency, timeout)
		fs = findings.Drop(fs, ignore)

		output.PrintErrors(os.Stderr, errs)

		if err := renderAuditFindings(fs); err != nil {
			return fmt.Errorf("rendering findings: %w", err)
		}
		if auditFailOn != "" && findings.AnyAtOrAbove(fs, failOn) {
			// Findings at/above the threshold are a successful scan outcome, not
			// an error: signal exit code 2 to the caller while staying silent so
			// Cobra prints no "Error:" line on top of the rendered findings.
			cmd.SilenceErrors = true
			return &exitError{code: auditExitFindings}
		}
		return nil
	},
}

// renderAuditFindings writes the findings in the requested output format.
func renderAuditFindings(fs []findings.Finding) error {
	if strings.EqualFold(outputFormat, "sarif") {
		return findings.RenderSARIF(os.Stdout, fs, version)
	}
	if len(fs) == 0 && strings.EqualFold(outputFormat, "table") {
		fmt.Println("No findings.")
		return nil
	}
	return renderCLITable(nil, outputFormat, noHeader, func(w io.Writer) error {
		return findings.Render(w, fs, outputFormat, noHeader)
	})
}

// dropIgnored wraps the chunk stream, removing suppressed findings before the
// TUI sees them.
func dropIgnored(ch <-chan audit.CostChunk, ignore map[string]bool) <-chan audit.CostChunk {
	if len(ignore) == 0 {
		return ch
	}
	out := make(chan audit.CostChunk, 8)
	go func() {
		defer close(out)
		for c := range ch {
			c.Findings = findings.Drop(c.Findings, ignore)
			out <- c
		}
	}()
	return out
}

// parseIgnoreIDs validates --ignore values against the check registry, so a
// typo fails loudly instead of silently suppressing nothing.
func parseIgnoreIDs(ids []string) (map[string]bool, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ignore := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.ToUpper(strings.TrimSpace(id))
		if _, ok := findings.CheckByID(id); !ok {
			return nil, fmt.Errorf("unknown check ID %q in --ignore (known IDs: %s)", id, strings.Join(knownCheckIDs(), ", "))
		}
		ignore[id] = true
	}
	return ignore, nil
}

func knownCheckIDs() []string {
	checks := findings.Checks()
	ids := make([]string, len(checks))
	for i, c := range checks {
		ids[i] = c.ID
	}
	return ids
}

// validateAuditCategories rejects unknown --only values up front.
func validateAuditCategories(only []string) error {
	for _, c := range only {
		known := false
		for _, k := range auditCategories {
			if strings.EqualFold(c, k) {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("unknown audit category %q (available: %s)", c, strings.Join(auditCategories, ", "))
		}
	}
	return nil
}

func init() {
	auditCmd.Flags().StringSliceVar(&auditOnly, "only", nil,
		"restrict to these finding categories (available: "+strings.Join(auditCategories, ", ")+")")
	auditCmd.Flags().BoolVar(&auditTUI, "tui", false,
		"explore the findings interactively instead of printing")
	auditCmd.Flags().StringVar(&auditFailOn, "fail-on", "",
		"exit with code 2 if findings at or above this severity exist: critical, warning, info")
	auditCmd.Flags().StringSliceVar(&auditIgnore, "ignore", nil,
		"suppress findings by check ID (e.g. COST-EBS-002)")
	_ = auditCmd.RegisterFlagCompletionFunc("only",
		cobra.FixedCompletions(auditCategories, cobra.ShellCompDirectiveNoFileComp))
	_ = auditCmd.RegisterFlagCompletionFunc("fail-on",
		cobra.FixedCompletions([]string{"critical", "warning", "info"}, cobra.ShellCompDirectiveNoFileComp))
	_ = auditCmd.RegisterFlagCompletionFunc("ignore",
		func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			return knownCheckIDs(), cobra.ShellCompDirectiveNoFileComp
		})
	rootCmd.AddCommand(auditCmd)
}
