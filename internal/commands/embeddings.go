package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/run"
)

func (a *App) embeddings() *cli.Command {
	return &cli.Command{
		Name:  "embeddings",
		Usage: "manage the embeddings of the prompt search (docs/runbooks/change-embedding-model.md)",
		Commands: []*cli.Command{
			{
				Name:  "run",
				Usage: "make the missing embeddings now, instead of within the hour",
				Flags: []cli.Flag{environmentFlag(), yesFlag()},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(ctx, cmd); err != nil {
						return err
					}
					env, err := a.environment(cmd)
					if err != nil {
						return err
					}
					if err := a.confirm(ctx, cmd, env, "make the missing embeddings"); err != nil {
						return err
					}
					return a.runEmbeddings(ctx, a.cluster(env))
				},
			},
			{
				Name:  "model",
				Usage: "show the model the embeddings server runs",
				Flags: []cli.Flag{environmentFlag()},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(ctx, cmd); err != nil {
						return err
					}
					env, err := a.environment(cmd)
					if err != nil {
						return err
					}
					return a.showModel(ctx, a.cluster(env))
				},
			},
		},
	}
}

var updated = regexp.MustCompile(`(?m)^\S+: (\d+) prompt\(s\) updated`)

func (a *App) runEmbeddings(ctx context.Context, cluster *kube.Cluster) error {
	job := fmt.Sprintf("embeddings-potj-%d", time.Now().Unix())
	if _, err := run.Output(ctx, a.Runner, cluster.Kubectl("create", "job", job, "--from=cronjob/potj-update-embeddings")); err != nil {
		return err
	}
	a.notef("Started the Job %s; it goes on if you stop this command\n", job)

	// The log can't be read before the pod runs. It may also stop early, when
	// the connection is lost, so it does not tell whether the Job is done.
	follow := cluster.Kubectl("logs", "job/"+job, "--follow")
	follow.Stdout = a.Stdout
	for range 100 {
		if a.Runner.Run(ctx, follow) == nil {
			break
		}
		if state, err := cluster.Job(ctx, job); err != nil {
			return err
		} else if state != kube.JobRunning {
			break
		}
		if err := kube.Sleep(ctx, 3*time.Second); err != nil {
			return err
		}
	}
	// The CronJob stops a run after 50 minutes.
	if err := cluster.WaitJob(ctx, job, time.Hour); err != nil {
		return fmt.Errorf("%w; it is kept, so you can look at it. A run is stopped after 50 minutes: "+
			"the next hourly one goes on where it was", err)
	}
	log, err := run.Output(ctx, a.Runner, cluster.Kubectl("logs", "job/"+job))
	if err != nil {
		return err
	}
	if _, err := run.Output(ctx, a.Runner, cluster.Kubectl("delete", "job", job)); err != nil {
		return err
	}
	lines := updated.FindAllSubmatch(log, -1)
	if len(lines) == 0 {
		return errors.New("the log doesn't say how many prompts were updated")
	}
	total := 0
	for _, line := range lines {
		n, err := strconv.Atoi(string(line[1]))
		if err != nil {
			return err
		}
		total += n
	}
	if total == 0 {
		a.printf("\nNothing left to do: every prompt has its embedding\n")
	} else {
		a.printf("\n%d prompt(s) updated. Run this again to check that nothing is left\n", total)
	}
	return nil
}

var forwarding = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+)`)

// portWriter finds the local port in what kubectl port-forward prints.
type portWriter struct {
	buffer bytes.Buffer
	port   chan string // room for one
}

func (w *portWriter) Write(data []byte) (int, error) {
	w.buffer.Write(data)
	if match := forwarding.FindSubmatch(w.buffer.Bytes()); match != nil && bytes.Contains(w.buffer.Bytes(), []byte("\n")) {
		select {
		case w.port <- string(match[1]):
		default: // already told
		}
	}
	return len(data), nil
}

func (a *App) showModel(ctx context.Context, cluster *kube.Cluster) error {
	forward, stop := context.WithCancel(ctx)
	defer stop()
	out := &portWriter{port: make(chan string, 1)}
	command := cluster.Kubectl("port-forward", "service/potj-embeddings", ":8080")
	command.Stdout = out
	var ended error
	done := make(chan struct{})
	go func() {
		defer close(done)
		ended = a.Runner.Run(forward, command)
	}()

	var port string
	select {
	case port = <-out.port:
	case <-done:
		select {
		case port = <-out.port:
		default:
			return fmt.Errorf("can't reach the embeddings server: %w", errors.Join(ended, ctx.Err()))
		}
	}
	model, dimensions, err := a.askModel(ctx, "http://127.0.0.1:"+port)
	stop()
	<-done // it was stopped, so how it ended says nothing
	if err != nil {
		return err
	}
	a.printf("%s, %d dimensions\n", model, dimensions)
	return nil
}

func (a *App) askModel(ctx context.Context, url string) (model string, dimensions int, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/embeddings",
		bytes.NewReader([]byte(`{"model": "", "input": ["test"]}`)))
	if err != nil {
		return "", 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := a.HTTP.Do(request)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = response.Body.Close() }()
	var answer struct {
		Model string `json:"model"`
		Data  []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&answer) != nil || len(answer.Data) != 1 {
		return "", 0, fmt.Errorf("unexpected answer from the embeddings server: %s", response.Status)
	}
	return answer.Model, len(answer.Data[0].Embedding), nil
}
