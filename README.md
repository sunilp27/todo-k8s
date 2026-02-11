# Todo App — Kubernetes + Vault Demo

A production-ready 3-tier Todo application on Kubernetes with HashiCorp Vault secret injection.

## Architecture

```
┌──────────────────────────────────────────────────────────────────────────┐
│  Namespace: vault                                                        │
│  ┌───────────────┐                                                       │
│  │  Vault Server  │  ← Stores secrets (dev mode, in-memory)              │
│  │  (vault-0)     │                                                      │
│  └───────┬───────┘                                                       │
│          │                                                               │
│  ┌───────┴──────────────────┐                                            │
│  │  Vault Agent Injector    │  ← MutatingWebhook, watches ALL namespaces │
│  │  (vault-agent-injector)  │                                            │
│  └──────────────────────────┘                                            │
└──────────────────────────────────────────────────────────────────────────┘
           │ Injects sidecar into annotated pods
           ▼
┌──────────────────────────────────────────────────────────────────────────┐
│  Namespace: todo-app                                                     │
│                                                                          │
│  ┌─────────────────────────────────────┐                                 │
│  │  todo-backend (Deployment, 2 pods)  │                                 │
│  │  ├── backend container (Go)         │                                 │
│  │  └── vault-agent sidecar ───────────┼─→ Reads secret from Vault      │
│  │      writes to /vault/secrets/      │   server, injects as file       │
│  └──────────────┬──────────────────────┘                                 │
│                 │ SQL                                                     │
│  ┌──────────────▼──────────────────────┐  ┌───────────────────────────┐  │
│  │  postgres (StatefulSet, 1 pod)      │  │  todo-frontend (Nginx, 2) │  │
│  │  PersistentVolumeClaim → data       │  │  Serves HTML/JS           │  │
│  │  survives reboots                   │  │  Proxies /api → backend   │  │
│  └─────────────────────────────────────┘  └───────────────────────────┘  │
│                                                                          │
│  Ingress (nginx) → todo.local                                            │
└──────────────────────────────────────────────────────────────────────────┘
```

### Tech Stack

| Layer | Technology | Details |
|-------|-----------|---------|
| **Frontend** | Nginx + HTML/JS | Static SPA, proxies `/api` to backend |
| **Backend** | Go (stdlib) | REST API, distroless image (~2 MB) |
| **Database** | PostgreSQL 15 | StatefulSet with PVC for persistence |
| **Secrets** | HashiCorp Vault | Agent sidecar injects secrets as files |
| **Packaging** | Helm 3 | Templated K8s manifests |
| **Infrastructure** | Terraform (optional) | Can deploy the Helm chart via code |
| **Cluster** | Minikube | Local K8s for development |

### How Vault Secret Injection Works

```
1. Vault Agent Injector (webhook) watches for new pods
2. Backend pod has Vault annotations → sidecar auto-injected
3. Sidecar authenticates to Vault via Kubernetes auth
4. Sidecar fetches secret from: secret/data/todo-app/config
5. Sidecar writes password to: /vault/secrets/db-creds
6. Go backend reads the file → connects to Postgres
7. If Vault unavailable → falls back to K8s Secret env var
```

### Password Source Priority (in Go backend)

```
1. /vault/secrets/db-creds  (Vault agent file)     ← preferred
2. DB_PASSWORD env var       (K8s Secret)           ← fallback
3. Hardcoded default         (intentionally wrong)  ← fails on purpose
```

## Directory Structure

```
todo/
├── backend/              # Go backend (REST API)
│   ├── main.go           # HTTP server, DB connection, Vault file reader
│   ├── Dockerfile        # Multi-stage build → distroless image
│   ├── go.mod
│   └── go.sum
├── frontend/             # Nginx frontend
│   ├── index.html        # SPA with error banner for API failures
│   ├── nginx.conf        # Proxies /api → backend service
│   └── Dockerfile
├── k8s/                  # Raw Kubernetes manifests (manual deploy)
│   ├── namespace.yaml
│   ├── secrets.yaml
│   ├── configmap.yaml
│   ├── postgres.yaml
│   ├── backend.yaml
│   ├── frontend.yaml
│   ├── ingress.yaml
│   └── hpa.yaml
├── todo-chart/           # Helm chart (recommended deploy)
│   ├── Chart.yaml
│   ├── values.yaml       # All configurable values
│   └── templates/
│       ├── backend.yaml  # Vault annotations (conditional)
│       ├── frontend.yaml
│       ├── postgres.yaml
│       ├── configmap.yaml
│       ├── secret.yaml
│       ├── ingress.yaml
│       └── hpa.yaml
├── terraform/            # Terraform (alternative deploy)
│   └── main.tf          # Deploys Helm chart via Terraform
├── docker-compose.yaml   # Local dev (no K8s needed)
└── README.md
```

## Prerequisites

- Docker
- Minikube (`curl -LO https://storage.googleapis.com/minikube/releases/latest/minikube-linux-amd64 && sudo install minikube-linux-amd64 /usr/local/bin/minikube`)
- kubectl
- Helm 3 (`curl https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | bash`)
- K9s (optional, `curl -sS https://webinstall.dev/k9s | bash`)

---

## Quick Start — Full Setup (Vault + Todo App)

### Step 1: Start Minikube

```bash
minikube start
minikube addons enable ingress
eval $(minikube docker-env)
```

### Step 2: Build Docker Images

```bash
docker build -t todo-backend:latest ./backend
docker build -t todo-frontend:latest ./frontend
```

### Step 3: Install Vault

```bash
# Add Helm repo
helm repo add hashicorp https://helm.releases.hashicorp.com
helm repo update

# Install Vault in dev mode
helm install vault hashicorp/vault \
  --namespace vault \
  --create-namespace \
  --set "server.dev.enabled=true"

# Wait for Vault to be ready
kubectl wait --for=condition=ready pod/vault-0 -n vault --timeout=120s
```

### Step 4: Configure Vault

```bash
# Store the database password
kubectl exec -n vault vault-0 -- vault kv put secret/todo-app/config \
  password="supersecretpassword"

# Enable Kubernetes auth method
kubectl exec -n vault vault-0 -- vault auth enable kubernetes

kubectl exec -n vault vault-0 -- sh -c \
  'vault write auth/kubernetes/config \
    kubernetes_host="https://$KUBERNETES_PORT_443_TCP_ADDR:443"'

# Create access policy
kubectl exec -n vault vault-0 -- sh -c 'vault policy write todo-app - <<EOF
path "secret/data/todo-app/config" {
  capabilities = ["read"]
}
EOF'

# Bind the policy to the todo-app service account
kubectl exec -n vault vault-0 -- vault write auth/kubernetes/role/todo-app \
  bound_service_account_names=default \
  bound_service_account_namespaces=todo-app \
  policies=todo-app \
  ttl=1h
```

### Step 5: Deploy the Todo App

```bash
helm install todo-app ./todo-chart \
  --namespace todo-app \
  --create-namespace
```

### Step 6: Configure Access

```bash
# Get Minikube IP
MINIKUBE_IP=$(minikube ip)

# Add to /etc/hosts
echo "$MINIKUBE_IP todo.local" | sudo tee -a /etc/hosts
```

### Step 7: Verify

```bash
# Check pods — backend should show 2/2 (Vault sidecar)
kubectl get pods -n todo-app

# Check password source in logs
kubectl logs -n todo-app deploy/todo-backend -c todo-backend | head -5
# Expected: ✅ password source: VAULT FILE (/vault/secrets/db-creds)

# Open the app
# http://todo.local
```

---

## Monitoring & Dashboards

### K9s (Terminal UI)

```bash
k9s
```

Useful commands inside K9s:
| Key | Action |
|-----|--------|
| `:pods` | View all pods |
| `:svc` | View all services |
| `:deploy` | View deployments |
| `:ns` | Switch namespace |
| `l` | View logs for selected pod |
| `d` | Describe selected resource |
| `ctrl+d` | Delete selected resource |
| `/` | Filter/search |
| `0` | Show all namespaces |

### Minikube Dashboard (Web UI)

```bash
minikube dashboard
```

Opens the Kubernetes Dashboard in your browser. Shows pods, deployments, services, configmaps, secrets, and more.

### Vault UI

```bash
kubectl port-forward svc/vault -n vault 8200:8200
```

Open http://localhost:8200
- **Method**: Token
- **Token**: `root` (dev mode default)

Browse to **Secrets → secret/ → todo-app/ → config** to see the stored password.

---

## Useful Commands

### Checking Status

```bash
# All resources in todo-app namespace
kubectl get all -n todo-app

# Vault status
kubectl exec -n vault vault-0 -- vault status

# Backend password source (debug endpoint)
kubectl port-forward -n todo-app deploy/todo-backend 8080:8080 &
curl http://localhost:8080/health/status
# Returns: {"database":"connected","passwordSource":"VAULT_FILE"}

# Backend logs
kubectl logs -n todo-app deploy/todo-backend -c todo-backend | head -20

# Vault sidecar logs
kubectl logs -n todo-app deploy/todo-backend -c vault-agent
```

### Rebuilding & Redeploying

```bash
eval $(minikube docker-env)
docker build -t todo-backend:latest ./backend
docker build -t todo-frontend:latest ./frontend
helm upgrade todo-app ./todo-chart --namespace todo-app
kubectl rollout restart deployment todo-backend todo-frontend -n todo-app
```

### Nuclear Reset (Delete Everything & Start Fresh)

```bash
# Delete both namespaces
kubectl delete namespace todo-app
kubectl delete namespace vault

# Clean up Vault cluster-scoped resources
kubectl get clusterrole,clusterrolebinding,mutatingwebhookconfiguration \
  -o name | grep vault | xargs kubectl delete 2>/dev/null

# Then re-run Steps 2-7 above
```

### Deleting Postgres Data

Postgres uses a PersistentVolumeClaim — data survives pod restarts and reboots.

```bash
# Delete the StatefulSet and its PVC
kubectl delete statefulset postgres -n todo-app
kubectl get pvc -n todo-app                    # find the PVC name
kubectl delete pvc <pvc-name> -n todo-app      # delete it

# Or nuke the whole namespace
kubectl delete namespace todo-app
```

---

## Deploy Without Vault

If you want to skip Vault and use K8s Secrets only:

```bash
helm install todo-app ./todo-chart \
  --namespace todo-app \
  --create-namespace \
  --set backend.vault.enabled=false
```

Backend pods will show **1/1** (no sidecar) and use the `DB_PASSWORD` env var from the K8s Secret.

---

## Alternative Deployment Methods

### Option A: Raw Manifests (no Helm, no Vault)

```bash
kubectl apply -f k8s/namespace.yaml
kubectl apply -f k8s/secrets.yaml
kubectl apply -f k8s/configmap.yaml
kubectl apply -f k8s/postgres.yaml
kubectl apply -f k8s/backend.yaml
kubectl apply -f k8s/frontend.yaml
kubectl apply -f k8s/ingress.yaml
```

### Option B: Docker Compose (local dev, no K8s)

```bash
docker compose up
# App available at http://localhost:8080
```

### Option C: Terraform

```bash
cd terraform
terraform init
terraform apply
```

---

## Production Considerations

| Feature | Implementation |
|---------|---------------|
| **Multi-stage builds** | Go binary compiled in builder, copied to distroless (~2 MB) |
| **Non-root users** | Backend uses distroless nonroot, Nginx uses default non-root |
| **Persistent storage** | Postgres StatefulSet with PVC — data survives reboots |
| **Liveness/Readiness probes** | K8s auto-restarts stuck pods, holds traffic until ready |
| **Resource limits** | CPU/memory limits prevent resource starvation |
| **Secret management** | Vault injects secrets as files, no env var exposure |
| **Rolling updates** | Zero-downtime deployments via K8s rolling strategy |
| **Graceful shutdown** | Go backend handles SIGTERM to drain connections |
| **HPA** | Auto-scales backend from 2→10 pods based on CPU |
| **Error handling** | Frontend shows error banner with password source for debugging |

## Important Notes

> **Vault dev mode is ephemeral.** All Vault configuration (secrets, policies, auth) is stored in memory.
> After a Minikube reboot, you must re-run Step 4 (Configure Vault).
> For persistent Vault, deploy with a file/Consul storage backend.
