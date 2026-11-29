# Deployment

This document describes how to deploy the application with Docker (recommended) or as a standalone binary.

## Deployment with Docker Compose (Recommended)

Docker Compose provides container isolation, automatic restarts, and persistent storage.

### Prerequisites
- Docker Engine installed.
- Docker Compose plugin installed.

### Setup Steps

1. Clone the project repository to your host:
   ```bash
   git clone <repository-url>
   cd ethold
   ```

2. Create your `.env` configuration file:
   ```bash
   cp .env.example .env
   ```

3. Edit `.env` with your actual PENS credentials and optional Telegram tokens.

4. Start the container in detached mode:
   ```bash
   docker compose up -d
   ```

5. Check the application logs:
   ```bash
   docker compose logs -f
   ```

### Docker Compose Architecture

The `docker-compose.yml` file defines:
- **Build Context:** Builds from the local `Dockerfile`.
- **Environment:** Reads from optional `.env` file or directly defined `environment:` variables.
- **Volumes:** Creates a named volume `state` mounted at `/app/data/`.
- **Command:** Passes `--state /app/data/attended_keys.json` to store records on persistent storage.
- **Restart Policy:** `unless-stopped` restarts the service after server reboot.

### Resource-Constrained Environments

For low-memory VPS instances or Raspberry Pi devices running small container memory caps (e.g. 64MB):
- **Soft Memory Limit (`GOMEMLIMIT`):** Set `GOMEMLIMIT=48MiB` to make the Go garbage collector trigger proactively before container cgroup limits are exceeded during transient scan spikes.
- **Garbage Collection Target (`GOGC`):** Default `GOGC=100` is well-suited for steady-state heap (< 4 MB). In extremely tight setups, `GOGC=80` can be used to trim retained heap between scan cycles at negligible CPU cost.
- **Docker Compose Memory Limit:** Set `deploy.resources.limits.memory: 64M` alongside `GOMEMLIMIT=48MiB` to enforce a strict memory boundary.

---

## Standalone Binary Deployment

You can run the application directly on a Linux server without Docker.

### Build the Binary

Compile a stripped binary with disabled CGO:
```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o ethold ./cmd/ethold
```

### Running the Binary

Run directly with flags or environment variables:
```bash
./ethold --config .env --state attended_keys.json
```

---

## Active-Standby High Availability Deployment

To run two redundant instances on separate hosts across a network or cloud environments:

### Node 1 (Primary / Lower Priority)
```bash
./ethold \
  --config .env \
  --ha-peer 192.168.1.2:7400 \
  --ha-bind :7400 \
  --ha-secret "your-shared-cluster-secret" \
  --ha-priority 0
```

### Node 2 (Secondary / Standby)
```bash
./ethold \
  --config .env \
  --ha-peer 192.168.1.1:7400 \
  --ha-bind :7400 \
  --ha-secret "your-shared-cluster-secret" \
  --ha-priority 1
```

Both instances use identical student credentials. Node 1 assumes initial leadership while Node 2 stands by. If Node 1 fails or stops sending heartbeats for 6 seconds, Node 2 promotes itself to leader, logs in to CAS, and resumes attendance scanning.

