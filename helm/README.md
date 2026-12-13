# 业问 Octo Helm deployment reference

[Octo source](https://github.com/90le/octo-weknora) · [Build guide](../docs/ops/deploy.md) · [Upstream project](https://github.com/Tencent/WeKnora)

**This chart still defaults to upstream `wechatopenai/weknora-*` image repositories.** A chart version or tag alone cannot select Octo code or guarantee an upstream tag exists. To deploy Octo, build the app, frontend and DocReader from the same checkout, then set all three image repositories and tags explicitly.

Use the [Octo Compose configuration](../deploy/octo/compose.yaml) and build guide as the reference for the fork's services. The chart covers a subset of that stack. Validate database migrations, model access, storage and any extra services separately before using it in a cluster.

## Render a preview

Use Helm 3.10+ and Kubernetes 1.25+ for this chart. Local rendering needs Helm only. Save the following file outside the repository as `values-octo.yaml`. The registry, tags and Secret name are placeholders. Replace them with images your nodes can pull and a [managed Secret](#secret-management) in your namespace.

```yaml
# values-octo.yaml
app:
  image:
    repository: registry.example.com/octo-weknora-app
    tag: "replace-with-build-tag-anydoc"
frontend:
  image:
    repository: registry.example.com/octo-weknora-ui
    tag: "replace-with-build-tag"
docreader:
  image:
    repository: registry.example.com/octo-weknora-docreader
    tag: "replace-with-build-tag"
secrets:
  existingSecret: octo-credentials
```

Run from the repository root with `OCTO_VALUES` set to the file path. Inspect the images, service names and storage in the rendered manifests. These commands make no cluster changes.

```bash
helm lint ./helm -f "${OCTO_VALUES:?Set OCTO_VALUES to your values-octo.yaml path}"
helm template octo ./helm --namespace octo -f "$OCTO_VALUES"
```

The chart name, template helpers, labels and some storage defaults retain the `weknora` identifier for compatibility. New examples use the release name and namespace `octo`. For an existing installation, keep its release name, namespace, claims, Secret and service names.

## Architecture

```
                    ┌─────────────┐
                    │   Ingress   │
                    └──────┬──────┘
                           │
           ┌───────────────┴───────────────┐
           │                               │
           ▼                               ▼
    ┌─────────────┐                 ┌─────────────┐
    │  Frontend   │                 │   Backend   │
    │  (Vue.js)   │                 │   (Go/Gin)  │
    └─────────────┘                 └──────┬──────┘
                                           │
                    ┌──────────────────────┼──────────────────────┐
                    │                      │                      │
                    ▼                      ▼                      ▼
             ┌─────────────┐        ┌─────────────┐        ┌─────────────┐
             │  Docreader  │        │  PostgreSQL │        │    Redis    │
             │   (gRPC)    │        │  (ParadeDB) │        │   (Queue)   │
             └─────────────┘        └─────────────┘        └─────────────┘
```

## Installation

After reviewing the preview, create an isolated namespace, provision its Secret and storage, and verify access to the image registry. For a new test installation:

```bash
helm install octo ./helm --namespace octo -f "${OCTO_VALUES:?Set OCTO_VALUES first}"
```

For external access, configure an Ingress controller and set a hostname and TLS Secret. For a local model backend, supply its reachable address through `app.extraEnv`. For example, merge these settings into your private override file:

```yaml
ingress:
  enabled: true
  host: octo.example.com
  tls:
    enabled: true
    secretName: octo-tls
app:
  extraEnv:
    - name: OLLAMA_BASE_URL
      value: http://ollama.ollama:11434
```

### Storage and rollout

For the default local file storage, use one App replica and an update strategy that releases the old Pod's volume before starting its replacement. Save this as a separate override. Adapt the storage class, hostname and TLS Secret to your environment.

```yaml
# values-production.yaml
global:
  storageClass: "fast-ssd"

app:
  replicaCount: 1
  strategy:
    type: Recreate
  resources:
    requests:
      cpu: 500m
      memory: 1Gi
    limits:
      cpu: 2
      memory: 4Gi

postgresql:
  persistence:
    size: 100Gi

ingress:
  enabled: true
  host: octo.example.com
  tls:
    enabled: true
    secretName: octo-tls
```

```bash
helm template octo ./helm --namespace octo \
  -f "${OCTO_VALUES:?Set OCTO_VALUES first}" -f values-production.yaml
```

The chart-created data-files PVC uses `ReadWriteOnce` (RWO). RWO allows several
Pods to mount the volume on the same node. It does not provide shared writable
access across nodes. When `app.strategy.type` is omitted, the chart detects this
single-writer storage and defaults to `Recreate`, which terminates the old Pods
before starting replacements. **App upgrades have downtime**. Volume
detach/attach can still take time. This strategy does not make RWO storage
suitable for multiple App replicas across nodes. See Kubernetes documentation on
[access modes](https://kubernetes.io/docs/concepts/storage/persistent-volumes/#access-modes)
and [Deployment strategies](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#strategy).

For multiple App replicas using local storage, first provision and verify a
shared filesystem PVC that supports `ReadWriteMany` (RWX) on the intended nodes.
Apply the following override together with `values-production.yaml`:

```yaml
# values-shared-storage.yaml
app:
  replicaCount: 3
  strategy:
    type: RollingUpdate

dataFiles:
  persistence:
    enabled: true
    existingClaim: weknora-shared-files  # Pre-provisioned, verified RWX PVC
```

```bash
helm template octo ./helm --namespace octo \
  -f "${OCTO_VALUES:?Set OCTO_VALUES first}" -f values-production.yaml \
  -f values-shared-storage.yaml
```

The existing claim must be in the release namespace and allow the App containers
to read and write `/data/files`. The chart references it without creating or
validating its access mode. All App replicas must see the same files. Disabling
persistence or assigning independent local volumes does not provide shared
storage. This override addresses App file storage only, not high availability
for the chart's database or other components. Object storage is another option
only after configuring the provider and checking that all paths needed by your
deployment are accessible to every replica.

### Mounting Extra Volumes into the App Pod

The chart mounts a single `data-files` volume by default. Use
`app.extraVolumes` and `app.extraVolumeMounts` to attach additional ConfigMaps,
Secrets, PVCs, `emptyDir` or any other volume type to the backend container —
for example a CA bundle, a config file, or a credentials Secret:

```yaml
app:
  extraVolumes:
    - name: ca-bundle
      configMap:
        name: my-ca-bundle
    - name: credentials
      secret:
        secretName: my-credentials
  extraVolumeMounts:
    - name: ca-bundle
      mountPath: /etc/ssl/certs/custom
      readOnly: true
    - name: credentials
      mountPath: /etc/credentials
      readOnly: true
```

Both lists are rendered verbatim, so any field Kubernetes accepts in
`spec.template.spec.volumes` and in a container's `volumeMounts` may be used.

**Requirements and caveats:**

- The referenced ConfigMap, Secret or PVC must already exist in the namespace.
  The chart does not create them.
- Each `name` in `extraVolumeMounts` must match a `name` in `extraVolumes`;
  otherwise the API server rejects the Pod.
- `dataFiles.persistence.enabled` still governs only the built-in `data-files`
  volume. Extra volumes are unaffected by it.
- Verify the rendering before applying:
  `helm template octo ./helm -f "$OCTO_VALUES" -f values-production.yaml`

## Configuration

### Service names

Optional Service name overrides preserve the following defaults:

| Parameter | Default when omitted or empty |
|-----------|-------------------------------|
| `app.service.name` | `app` |
| `frontend.service.name` | `frontend` |
| `postgresql.service.name` | `postgres` |
| `redis.service.name` | `redis` |
| `docreader.service.name` | `docreader` |
| `neo4j.service.name` | `neo4j` (when enabled) |

For example, use `service-names.yaml` to target these existing service names:

```yaml
app:        {service: {name: weknora-app}}
frontend:   {service: {name: weknora-frontend}}
postgresql: {service: {name: weknora-postgres}}
redis:      {service: {name: weknora-redis}}
docreader:  {service: {name: weknora-docreader}}
neo4j:      {service: {name: weknora-neo4j}}
```

Pass `-f service-names.yaml` alongside your other values. Names must be valid
Kubernetes Service names. Services, backend addresses, Ingress and installation
notes use these names consistently. Frontend's `APP_HOST` follows the App Service
unless `frontend.appHost` is explicitly set.

For multiple releases in one namespace, use distinct names for every enabled
Service (for example, `alpha-app` and `beta-app`). Defaults are not release-prefixed
and still collide. Configure separate Ingress hosts when needed.

Omitted or empty overrides preserve Service names on upgrade. Changing a name on
an existing installation requires a DNS/consumer cutover plan. Matching a
pre-existing Service name does not automatically transfer its ownership to Helm.

### Global Parameters

| Parameter | Description | Default |
|-----------|-------------|---------|
| `global.storageClass` | Storage class for PVCs | `""` |
| `global.imagePullSecrets` | Image pull secrets | `[]` |
| `global.maxFileSizeMB` | Maximum upload size in MB (frontend, app, docreader) | `50` |
| `global.podSecurityContext` | Pod security context | See values.yaml |
| `global.containerSecurityContext` | Container security context | See values.yaml |

### ServiceAccount

| Parameter | Description | Default |
|-----------|-------------|---------|
| `serviceAccount.create` | Create ServiceAccount | `true` |
| `serviceAccount.name` | ServiceAccount name | `""` |
| `serviceAccount.annotations` | ServiceAccount annotations | `{}` |

### App (Backend)

| Parameter | Description | Default |
|-----------|-------------|---------|
| `app.enabled` | Enable backend | `true` |
| `app.replicaCount` | Number of replicas | `1` |
| `app.strategy.type` | App update strategy: `RollingUpdate` or `Recreate`; empty selects `Recreate` for persistent non-RWX data-files storage and `RollingUpdate` otherwise | `""` |
| `app.strategy.rollingUpdate.maxSurge` | Extra Pods during rolling updates (integer or percentage); ignored with `Recreate` | `1` |
| `app.strategy.rollingUpdate.maxUnavailable` | Unavailable Pods during rolling updates (integer or percentage); ignored with `Recreate` | `0` |
| `app.image.repository` | Image repository | `wechatopenai/weknora-app` |
| `app.image.tag` | Image tag | `""` (uses appVersion) |
| `app.resources` | Resource limits | See values.yaml |
| `app.env` | Environment variables | See values.yaml |
| `app.extraEnv` | Additional env vars | `[]` |
| `app.extraVolumes` | Additional Pod volumes (rendered verbatim into `spec.template.spec.volumes`) | `[]` |
| `app.extraVolumeMounts` | Additional volume mounts for the app container (names must match `extraVolumes`) | `[]` |
| `app.podAnnotations` | Extra annotations for the app Pod template metadata (not the Deployment metadata); rendered verbatim into `spec.template.metadata.annotations` | `{}` |

### Data Files Storage

| Parameter | Description | Default |
|-----------|-------------|---------|
| `dataFiles.persistence.enabled` | Create or mount persistent uploaded-file storage | `true` |
| `dataFiles.persistence.accessModes` | Access modes for a chart-created data-files PVC; `ReadWriteMany` permits rolling App updates | `[ReadWriteOnce]` |
| `dataFiles.persistence.existingClaim` | Use a pre-provisioned PVC instead of creating one | `""` |

### Frontend

| Parameter | Description | Default |
|-----------|-------------|---------|
| `frontend.enabled` | Enable frontend | `true` |
| `frontend.replicaCount` | Number of replicas | `1` |
| `frontend.image.repository` | Image repository | `wechatopenai/weknora-ui` |
| `frontend.image.tag` | Image tag | `""` (uses appVersion) |

### DocReader

| Parameter | Description | Default |
|-----------|-------------|---------|
| `docreader.enabled` | Enable DocReader | `true` |
| `docreader.replicaCount` | Number of replicas | `1` |
| `docreader.image.repository` | Image repository | `wechatopenai/weknora-docreader` |
| `docreader.image.tag` | Image tag | `""` (uses appVersion) |

### PostgreSQL (ParadeDB)

| Parameter | Description | Default |
|-----------|-------------|---------|
| `postgresql.enabled` | Enable PostgreSQL | `true` |
| `postgresql.image.repository` | Image repository | `paradedb/paradedb` |
| `postgresql.image.tag` | Image tag | `v0.18.9-pg17` |
| `postgresql.persistence.enabled` | Enable persistence | `true` |
| `postgresql.persistence.size` | PVC size | `10Gi` |

### Redis

| Parameter | Description | Default |
|-----------|-------------|---------|
| `redis.enabled` | Enable Redis | `true` |
| `redis.image.repository` | Image repository | `redis` |
| `redis.image.tag` | Image tag | `7-alpine` |
| `redis.persistence.enabled` | Enable persistence | `true` |
| `redis.persistence.size` | PVC size | `1Gi` |

### Ingress

| Parameter | Description | Default |
|-----------|-------------|---------|
| `ingress.enabled` | Enable ingress | `false` |
| `ingress.className` | Ingress class | `nginx` |
| `ingress.host` | Hostname | `weknora.example.com` |
| `ingress.tls.enabled` | Enable TLS | `false` |
| `ingress.tls.secretName` | TLS secret name | `""` |

### Secrets

| Parameter | Description | Default |
|-----------|-------------|---------|
| `secrets.dbUser` | Database username | `postgres` |
| `secrets.dbPassword` | Database password | `""` (required) |
| `secrets.dbName` | Database name | `weknora` |
| `secrets.redisPassword` | Redis password | `""` (required) |
| `secrets.jwtSecret` | JWT signing secret | `""` (required) |
| `secrets.existingSecret` | Use existing secret | `""` |
| `secrets.docreaderToken` | Shared gRPC token for the bundled reader | Generated for a chart-managed Secret |
| `secrets.systemAesKey` | Stable encryption key, exactly 32 bytes | Generated for a chart-managed Secret |

### Optional Components

Only Neo4j has workload templates in this chart. Provision other optional services separately.

| Parameter | Description | Default |
|-----------|-------------|---------|
| `minio.enabled` | Reserved for MinIO storage | `false` |
| `neo4j.enabled` | Enable Neo4j (GraphRAG) | `false` |
| `qdrant.enabled` | Reserved for Qdrant | `false` |

## Security Best Practices

### Secret Management

Create a Secret in the release namespace and supply its name through `secrets.existingSecret`. Keep secret values out of Git, shell history and rendered manifests.

| When | Required keys |
| --- | --- |
| Application | `DB_USER`, `DB_PASSWORD`, `DB_NAME`, `REDIS_USERNAME`, `REDIS_PASSWORD`, `JWT_SECRET`, `SYSTEM_AES_KEY` |
| Bundled DocReader | `GRPC_AUTH_TOKEN` |
| Neo4j enabled | `NEO4J_USERNAME`, `NEO4J_PASSWORD` |

Keep `SYSTEM_AES_KEY` stable and exactly 32 bytes long. Losing this key prevents recovery of existing encrypted settings. If the chart manages the Secret, store a protected backup before upgrades.

### Pod security

Check each rendered workload's security context against its image. The defaults allow writable filesystems and some images may require root. Test non-root execution, writable paths and security profiles for your own images before applying stricter settings.

## Upgrading

Keep the original release and namespace. Review all image overrides, service names, storage and migration requirements against the previous version. Back up data and keys, rehearse the upgrade on an isolated copy and inspect `helm template` output with the same values files before applying changes.

### DocReader authentication on upgrade

Upgrade the App and DocReader images together with the chart. With the bundled
reader enabled, both workloads consume `GRPC_AUTH_TOKEN` from the same Secret.
Add this key before upgrading when using `secrets.existingSecret`. Otherwise
the chart generates a random value and reuses it on upgrades with cluster
lookup. For offline GitOps rendering, supply a stable value through a managed
Secret. Restart both workloads after manual rotation. Restrict network access
to trusted clients and use encrypted transport across trust boundaries.

## Removing a test installation

Confirm the release and namespace with `helm list -n octo` and inspect its persistent claims before uninstalling. Back up any data you need to keep. Check retention policies and handle shared claims independently. Do not delete claims by a broad label selector.

## Troubleshooting

### Check Pod Status
```bash
kubectl get pods -n octo -l app.kubernetes.io/instance=octo
```

### View Logs
```bash
# Backend logs
kubectl logs -n octo -l app.kubernetes.io/instance=octo,app.kubernetes.io/component=app -f

# Frontend logs
kubectl logs -n octo -l app.kubernetes.io/instance=octo,app.kubernetes.io/component=frontend -f
```

### Common Issues

**Pod stuck in Pending**
- Check if PVCs are bound: `kubectl get pvc -n octo`
- Verify storage class exists: `kubectl get sc`

**Connection refused errors**
- Wait for all pods to be Ready
- Check service endpoints: `kubectl get endpoints -n octo`

**Database connection errors**
- Verify secrets are correct
- Check PostgreSQL logs: `kubectl logs -n octo -l app.kubernetes.io/instance=octo,app.kubernetes.io/component=database`

## Contributing

See the [Octo development workflow](../docs/workflow/development.md). Run `helm lint ./helm` and `python -m unittest discover -s helm/tests -v` from the repository root with Helm and PyYAML installed.

## References

This Helm chart follows best practices from:
- [Helm Best Practices](https://helm.sh/docs/chart_best_practices/)
- [ArgoCD Helm Chart](https://github.com/argoproj/argo-helm)
- [Prometheus Helm Charts](https://github.com/prometheus-community/helm-charts)
- [cert-manager Helm Chart](https://github.com/cert-manager/cert-manager)

## License

This chart is licensed under the MIT License - see the [LICENSE](../LICENSE) file for details.
