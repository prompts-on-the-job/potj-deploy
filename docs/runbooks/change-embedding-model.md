# Runbook: change the embedding model

| | |
| --- | --- |
| **When** | The prompt search should use another embedding model, or a new revision of the current one |
| **Who** | A developer who can release kik-prompts, prompts-on-the-job and gomcp, and someone who can run the [upgrade runbook](upgrade-apps.md) |
| **Duration** | About a day to choose and measure the model, then a normal upgrade. A few thousand prompts take 15 minutes to an hour or more to process. |
| **Impact** | No downtime. Until a prompt has its new embedding, a search only finds it by its words. Searches are slower while prompts are processed, so deploy outside office hours. |
| **Rollback** | Deploy the previous release and make the embeddings again (see [Rolling back](#rolling-back)) |

The model is not a setting. It is defined in three places. The first two must
change in the same prompts-on-the-job release; gomcp has its own release, which
must be deployed together with it:

| Repository | File | What |
| --- | --- | --- |
| kik-prompts | `prompts/embeddings.py` | `MODEL`: name, dimensions, prefixes and maximum distance |
| prompts-on-the-job | `container/embeddings/Containerfile` | The model files in the image, and `SERVED_MODEL_NAME` |
| gomcp | `internal/embeddings/embeddings.go` | `ModelName`, `Dimensions`, `MaxDistance` and `queryPrefix` |

Every embedding is stored with the name of its model. A search skips
embeddings of another model, and Kik-OS and gomcp refuse answers from an embeddings
server that reports another name. A half-finished switch therefore gives
fewer results, never wrong ones. The database needs no migration, also not
for another number of dimensions.

## 1. Choose the model

- It supports Dutch. Compare the retrieval scores in
  [MTEB-NL](https://arxiv.org/html/2509.12340v1).
- [Text Embeddings Inference](https://huggingface.co/docs/text-embeddings-inference/supported_models)
  (TEI) supports it, on a CPU.
- Its licence allows our use.
- It is small enough. People search while they type, so a query should take
  well under 100 ms. The memory limit is 1 GiB (`embeddings.resources` in the
  chart); count on 4 bytes per parameter, plus room to work.

Write down from its model card: the number of dimensions, the maximum number
of tokens, and the text it expects in front of a query and a passage (for E5
models `query:` and `passage:`, each followed by a space).

**Check**: you have those values, and a commit hash of the model repository
on Hugging Face to pin.

## 2. Change kik-prompts

On a branch, change `MODEL` in `prompts/embeddings.py`:

```python
MODEL = Model(name='<organisation>/<model>', dimensions=<n>, max_distance=<n>,
              query_prefix='<text>', passage_prefix='<text>')
```

Keep the old `max_distance` for now; step 4 measures the new one.

The name must be different from the old one, or the old embeddings are not
replaced. For a new revision of the same model, or other prefixes, add a
suffix: `clips/e5-small-trm-nl@2`. Use exactly the same name in step 3.

**Check**: `uv run pytest` passes. Push the branch.

## 3. Change the embeddings image

In prompts-on-the-job, also on a branch:

1. In `container/embeddings/Containerfile`, change the commit URL in
   `ARG MODEL`, the checksum of `model.safetensors` (the SHA256 on its
   Hugging Face page), the list of files if the model has others, and
   `SERVED_MODEL_NAME`.
2. In `pyproject.toml`, pin kik-prompts to the commit from step 2, and run
   `uv lock`.

Build and start it with the Compose setup from its README:

```sh
docker compose build server assets embeddings
docker compose up -d
```

**Check**: the server reports the new name, and the number of dimensions is
right:

```sh
docker compose exec embeddings curl -s localhost:8080/v1/embeddings \
  -H 'Content-Type: application/json' -d '{"model": "", "input": ["test"]}' |
  jq '.model, (.data[0].embedding | length)'
```

## 4. Measure the maximum distance

`max_distance` decides which prompts are found by meaning only. It is
different for every model: too low and prompts are missed, too high and
every search returns unrelated ones.

Fill the local installation with at least twenty realistic prompts (more is
better; use prompts that are shared with all municipalities). Then make
their embeddings:

```sh
docker compose run --rm update-embeddings
```

Make a list of search terms: about twenty that should find a certain prompt
without using its words (*notulen* for a prompt about a *verslag*), and
about ten that should find nothing (*voetbaluitslagen*). Show the closest
prompts for each in a Django shell (`docker compose run --rm
update-embeddings shell`):

```python
from pgvector.django import CosineDistance
from prompts import embeddings
from prompts.models import Prompt

for q in ['notulen', 'voetbaluitslagen']:
    vector = embeddings.embed_query(q)
    print(q)
    found = Prompt.objects.using('default').filter(
        embedding_model=embeddings.MODEL.name).annotate(
        distance=CosineDistance('embedding_vector', vector)).order_by('distance')
    for prompt in found[:5]:
        print(f'  {prompt.distance:.2f}  {prompt.title}')

```

Choose a value above the distance of most right prompts, and below that of
the closest prompt for the unrelated terms. For `clips/e5-small-trm-nl`
those were 0.28–0.47 and 0.51, which gave 0.47. If the two overlap a lot,
the model is not suitable: go back to step 1.

Set `max_distance` in kik-prompts, and update the comment above `MODEL` with
what you measured.

**Check**: in the gallery, the terms find the right prompts, and the
unrelated terms find nothing.

## 5. Merge and release

1. Merge the kik-prompts pull request.
2. Pin its merge commit in prompts-on-the-job, update the model in
   `doc/adr/003-prompt-search.md`, merge, and merge the release pull request.
3. If the model needs more memory or CPU, change `embeddings.resources` in
   the chart. Staging has its own CPU value in
   `environments/staging/app.yaml`, because it runs on one node.
4. In gomcp, set the same name, dimensions, query prefix and maximum distance
   in `internal/embeddings/embeddings.go`, merge, and merge its release pull
   request. Deploy this version together with the prompts-on-the-job release:
   until both run, searches through MCP only look at the words.

**Check**: the prompts-on-the-job release has an `embeddings` image on ghcr.io,
and there is a new gomcp image.

## 6. Deploy

Follow the [upgrade runbook](upgrade-apps.md), and try it in staging. Approve
production outside office hours. During the rollout old and new pods run
side by side; searches then look at the words only.

**Check**: the new server runs. Do this and step 7
in the shell of `potj exec --env production`
([setup step 8](setup.md#8-credentials-for-the-environment)):

```sh
kubectl -n potj port-forward svc/potj-embeddings 8080:8080 &
sleep 2
curl -s localhost:8080/v1/embeddings -H 'Content-Type: application/json' \
  -d '{"model": "", "input": ["test"]}' | jq .model
kill %1
```

## 7. Make the new embeddings

The hourly CronJob does this by itself. To start at once:

```sh
kubectl -n potj create job --from=cronjob/potj-update-embeddings embeddings-switch
kubectl -n potj logs -f job/embeddings-switch
```

It stops after 50 minutes at most. What is left is done by the next hourly
run, so you don't need to restart it.

**Check**: a second run has nothing left to do. Its log shows
`0 prompt(s) updated` for `default` and for every municipality:

```sh
kubectl -n potj delete job embeddings-switch
kubectl -n potj create job --from=cronjob/potj-update-embeddings embeddings-switch
kubectl -n potj wait --for=condition=complete job/embeddings-switch --timeout=50m
kubectl -n potj logs job/embeddings-switch
kubectl -n potj delete job embeddings-switch
```

Then try a few of the terms from step 4 in the gallery.

## Rolling back

Go back to the previous release as in the
[upgrade runbook](upgrade-apps.md#rolling-back), then repeat step 7. The old
version skips the new embeddings and makes its own again. Prompts that had
not been processed yet still have their old embedding and work at once.

**Searches only find words after the switch.** Look in the log of `potj-web`
for `no embedding for a search`. If the error says that the server `runs` one
model, `not` another, the names in steps 2 and 3 differ. This needs a new
release; until then, search keeps working on words.

## Completion checklist

- [ ] Model chosen: Dutch, supported by TEI, licence, size
- [ ] `MODEL`, `SERVED_MODEL_NAME` and `ModelName` (gomcp) have the same, new
      name
- [ ] gomcp released with the same values as `MODEL`
- [ ] Maximum distance measured and set
- [ ] ADR-003 updated
- [ ] Chart resources fit the model
- [ ] Rehearsed in staging
- [ ] Deployed, and a second run updates 0 prompts
- [ ] Searches by meaning work in the gallery
