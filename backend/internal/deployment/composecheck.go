package deployment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Nickpap21/toft/backend/internal/composespec"
	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	serviceManager "github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/pkg/gitcred"
	"go.uber.org/zap"
)

// ErrNotRepositoryStack: Check now reads a compose file from a repository,
// and the service's isn't.
var ErrNotRepositoryStack = errors.New("only a compose file from a repository is checked this way: the service's is checked when it is saved")

// composeCheckTimeout bounds Check now's wait for a build slot and its
// fetch, as a deploy's clone is bounded by its time limit. The check and
// its record run after, unbounded by it, so a slow fetch can't cancel the
// record.
const composeCheckTimeout = 10 * time.Minute

// CheckCompose is Check now (POST /services/{id}/deploy-policy/check): it
// fetches a compose stack's repository as a deploy would (the branch's head,
// with the service's credentials and env vars) and records the deploy
// policy's check of it as the service's last check, by who. Nothing is
// built, uploaded or started, nothing runs on the service's server, and
// nothing else is written but what any check refreshes (an exception's
// pinned fingerprints, D-126): no deployment, no commit status, no memory
// defaults (memory isn't checked: a first deploy adds the defaults first).
// It runs after the answer; one per service at a time
// (deploypolicy.ErrCheckRunning).
func (s *Service) CheckCompose(ctx context.Context, who serviceManager.DeployCaller, serviceID string) (*deploypolicy.ComposeCheckRun, error) {
	if owned, err := s.serviceManager.CheckOwnership(ctx, serviceID, who.OrgID); err != nil || !owned {
		return nil, &refusal{refusedNotFound, "service not found"}
	}
	if who.Role == "viewer" {
		return nil, &refusal{refusedForbidden, "viewers cannot check a service's compose file"}
	}
	svc, err := s.serviceManager.Get(ctx, serviceID)
	if err != nil {
		s.log.Error("failed to fetch service for a compose check", zap.Error(err), zap.String("service_id", serviceID))
		return nil, &refusal{refusedFailed, "failed to load service configuration"}
	}
	if svc.SourceType != serviceManager.SourceTypeDockerCompose || svc.ComposeRepoURL == "" && svc.RepositoryID == "" {
		return nil, ErrNotRepositoryStack
	}
	if s.policy == nil {
		return nil, &refusal{refusedFailed, "the deploy policy isn't running"}
	}
	// Without its variables the file would be checked with other values
	// than a deploy's, and its findings pinned at those.
	envVars, err := s.envVarProvider.ListAllForDeployment(ctx, serviceID)
	if err != nil {
		s.log.Error("failed to fetch env vars for a compose check", zap.Error(err), zap.String("service_id", serviceID))
		return nil, &refusal{refusedFailed, "failed to load the service's variables"}
	}
	hostnames, certified, redirects := s.hostnamesForService(ctx, serviceID)
	run, done, err := s.policy.StartComposeCheck(serviceID)
	if err != nil {
		return nil, err
	}
	in := TriggerInput{
		ServiceID:       svc.ID,
		ServiceName:     svc.Name,
		ProjectID:       svc.ProjectID,
		RepositoryID:    svc.RepositoryID,
		ComposeRepoURL:  svc.ComposeRepoURL,
		ComposeFilePath: svc.ComposeFilePath,
		GitBranch:       svc.GitBranch,
		GitUsername:     svc.GitUsername,
		GitToken:        svc.GitToken,
		EnvVars:         withServiceURL(envVars, serviceManager.AccessControl{Redirects: redirects}.Serving(hostnames), certified),
	}
	go func() {
		done(s.checkCompose(context.WithoutCancel(ctx), in, svc.ServerID == "", who.UserID))
	}()
	return &run, nil
}

// checkCompose fetches the repository and records the check. Its error is
// why the check couldn't run, as the service's policy shows it.
func (s *Service) checkCompose(ctx context.Context, in TriggerInput, local bool, actorID string) error {
	dir, err := os.MkdirTemp("", "paas-check-*")
	if err != nil {
		s.log.Error("compose check: temp dir", zap.Error(err))
		return errors.New("couldn't make room for the repository on the panel")
	}
	defer os.RemoveAll(dir)

	branch := in.GitBranch
	if branch == "" {
		branch = "main"
	}
	fetchCtx, cancel := context.WithTimeout(ctx, composeCheckTimeout)
	defer cancel()
	release, ok := s.acquireBuildSlot(fetchCtx, nil, func(string) {})
	if !ok {
		return errors.New("timed out waiting for a build slot")
	}
	sha, err := s.fetchCompose(fetchCtx, in, branch, dir)
	release()
	if err != nil {
		return err
	}

	path := in.ComposeFilePath
	if path == "" {
		path = "docker-compose.yml"
	}
	envMap := kvsToMap(in.EnvVars)
	if !local {
		if err := composespec.StageDotEnv(dir, path, envMap); err != nil {
			return fmt.Errorf("couldn't write the compose .env file: %w", err)
		}
	}
	// The raw walk and the policy read the copy here; nothing runs on the
	// service's server, refused or not.
	d := s.policy.CheckComposeRepo(ctx, deploypolicy.RepoCheck{
		ServiceID:       in.ServiceID,
		ServiceName:     in.ServiceName,
		RepoDir:         dir,
		ComposeFilePath: path,
		CommitSHA:       sha,
		EnvVars:         in.EnvVars,
		Local:           local,
		CheckedBy:       actorID,
	})
	if d.SaveErr != nil {
		return errors.New("the file was checked, but the check couldn't be recorded; run it again")
	}
	return d.Err()
}

// fetchCompose puts the branch's head into dir, as a deploy does, and
// returns its commit. The project's own repository is read from its
// archive, without the deploy's commit status.
func (s *Service) fetchCompose(ctx context.Context, in TriggerInput, branch, dir string) (string, error) {
	if in.RepositoryID != "" {
		if s.repos == nil {
			return "", errors.New("this panel doesn't host git, so it can't read the project's repository")
		}
		a, err := s.repos.Archive(ctx, in.ProjectID, in.RepositoryID, branch)
		if err != nil {
			return "", fmt.Errorf("read the project's repository at %s: %w", branch, err)
		}
		untarErr := untar(a, dir)
		if err := closeArchive(a); err != nil {
			return "", fmt.Errorf("read the project's repository at %s: %w", branch, err)
		}
		if untarErr != nil {
			return "", fmt.Errorf("unpack the repository: %w", untarErr)
		}
		return a.SHA, nil
	}
	out, err := checkoutRepo(ctx, injectGitCredentials(in.ComposeRepoURL, in.GitUsername, in.GitToken), branch, "", dir)
	if err != nil {
		return "", gitcred.Failure("git clone failed", out, err)
	}
	head, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	if sha := strings.TrimSpace(string(head)); err == nil && isFullSHA(sha) {
		return sha, nil
	}
	return "", nil
}
