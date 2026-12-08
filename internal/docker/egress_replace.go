package docker

import (
	"context"
	"errors"
	"fmt"

	"github.com/docker/docker/api/types/container"
)

func startEgress(ctx context.Context, cli DockerClient, c egressComponent, v container.InspectResponse, restart bool) error {
	op, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	if v.State.Paused {
		return fmt.Errorf("%s is paused; unpause it before recovery", c.name())
	}
	if restart && v.State.Running {
		if err := stopEgress(op, cli, v.ID); err != nil {
			return fmt.Errorf("stop %s: %w", c.name(), err)
		}
	}
	if restart || !v.State.Running {
		if err := cli.ContainerStart(op, v.ID, container.StartOptions{}); err != nil {
			return fmt.Errorf("start %s: %w", c.name(), err)
		}
	}
	return waitEgress(ctx, cli, v.ID, c.name())
}

func reconcileGuard(ctx context.Context, cli DockerClient, guard egressComponent, prior container.InspectResponse, image string, restart bool) error {
	if containerID(prior) != "" && image == "" {
		return startEgress(ctx, cli, guard, prior, restart)
	}
	// The guard has no endpoint to reassign. Its old chain rules close on
	// stop, so an interrupted replacement does not create a direct path.
	if containerID(prior) != "" {
		op, cancel := context.WithTimeout(ctx, timeoutWrite)
		defer cancel()
		if err := stopEgress(op, cli, prior.ID); err != nil {
			return fmt.Errorf("stop %s: %w", guard.name(), err)
		}
		if err := cli.ContainerRemove(op, prior.ID, container.RemoveOptions{}); err != nil {
			return fmt.Errorf("remove owned %s: %w", guard.name(), err)
		}
	}
	id, err := guard.launch(ctx, cli, image, "")
	if err != nil {
		if cleanup := removeEgressContainer(cli, id); cleanup != nil {
			return errors.Join(err, cleanup)
		}
		if containerID(prior) == "" {
			return err
		}
		_, rollback := guard.launch(context.WithoutCancel(ctx), cli, prior.Image, "")
		if rollback != nil {
			return fmt.Errorf("%s replacement and rollback failed; verify the guard before retrying: %w", guard.name(), errors.Join(err, rollback))
		}
		return fmt.Errorf("%s replacement failed; restored the previous guard: %w", guard.name(), err)
	}
	return nil
}

func replaceProxy(ctx context.Context, cli DockerClient, proxy egressComponent, old container.InspectResponse, clientID, image, snapshot string) error {
	if containerID(old) == "" {
		id, err := proxy.launch(ctx, cli, image, snapshot)
		if err != nil {
			return errors.Join(err, removeEgressContainer(cli, id))
		}
		return nil
	}
	op, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	if old.State.Paused {
		return fmt.Errorf("%s is paused; unpause it before replacement", proxy.name())
	}
	if old.State.Running {
		if err := stopEgress(op, cli, old.ID); err != nil {
			return fmt.Errorf("stop owned %s: %w", proxy.name(), err)
		}
	}
	if err := cli.ContainerRename(op, old.ID, proxy.name()+"-rollback"); err != nil {
		return fmt.Errorf("could not preserve the previous %s; run ws proxy recover --mode %s: %w",
			proxy.name(), proxy.stack.Mode, err)
	}
	if err := cli.NetworkDisconnect(op, clientID, old.ID, false); err != nil {
		return rolledBack(ctx, cli, proxy, old.ID, clientID, fmt.Errorf("release gateway for replacement: %w", err))
	}

	id, err := proxy.launch(ctx, cli, image, snapshot)
	if err != nil {
		if cleanup := removeEgressContainer(cli, id); cleanup != nil {
			return fmt.Errorf("replacement failed and candidate cleanup failed; run ws proxy recover --mode %s: %w",
				proxy.stack.Mode, errors.Join(err, cleanup))
		}
		return rolledBack(ctx, cli, proxy, old.ID, clientID, err)
	}
	if err := removeEgressContainer(cli, old.ID); err != nil {
		return fmt.Errorf("%s is healthy but its owned rollback container remains; run ws proxy recover --mode %s: %w", proxy.name(), proxy.stack.Mode, err)
	}
	return nil
}

func rolledBack(ctx context.Context, cli DockerClient, proxy egressComponent, id, netID string, failure error) error {
	// The command may be interrupted; preserve rollback with its own deadline.
	ctx = context.WithoutCancel(ctx)
	if err := restoreProxy(ctx, cli, proxy, id, netID); err != nil {
		return fmt.Errorf("replacement failed and rollback is incomplete; run ws proxy recover --mode %s: %w",
			proxy.stack.Mode, errors.Join(failure, err))
	}
	return fmt.Errorf("replacement failed; restored the previous healthy %s: %w", proxy.name(), failure)
}

func restoreProxy(ctx context.Context, cli DockerClient, proxy egressComponent, id, clientID string) error {
	op, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	backup, err := proxy.inspect(op, cli, id, true)
	if err != nil {
		return err
	}
	if containerID(backup) == "" {
		return errors.New("previous proxy container is missing")
	}
	if backup.NetworkSettings.Networks[proxy.stack.ClientNetwork] == nil {
		// A stopped container keeps this config verbatim until its next start.
		endpoint := proxy.clientEndpoint()
		endpoint.NetworkID = clientID
		if err := cli.NetworkConnect(op, clientID, id, endpoint); err != nil {
			return fmt.Errorf("restore the previous client endpoint: %w", err)
		}
	}
	// The guard verifies the canonical name before allowing proxy ingress.
	if backup.Name != "/"+proxy.name() {
		if err := cli.ContainerRename(op, id, proxy.name()); err != nil {
			return fmt.Errorf("restore owned proxy name: %w", err)
		}
	}
	return startEgress(ctx, cli, proxy, backup, false)
}

func recoverProxy(ctx context.Context, cli DockerClient, proxy egressComponent, plan stackPlan, clientID string) error {
	if previous := containerID(plan.proxy); previous != "" {
		if isHealthy(plan.proxy) {
			return removeEgressContainer(cli, plan.backup.ID)
		}
		if err := removeEgressContainer(cli, previous); err != nil {
			return fmt.Errorf("remove unhealthy owned candidate: %w", err)
		}
	}
	return restoreProxy(ctx, cli, proxy, plan.backup.ID, clientID)
}
