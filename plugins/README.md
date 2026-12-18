# Standalone Plugins Directory

This directory holds standalone, zero-source-modification Sub2API plugins.

## Integration Conventions

- **Host Path**: `./plugins` (mounted read-only into `sub2api-plugin-host` at `/plugins-src:ro`; the official `sub2api` container has **zero** extra plugin mounts).
- **Isolated State Volume**: `sub2api_plugin_host_data` mounted at `/data` inside `sub2api-plugin-host` (stores installed plugin bundles, `plugin-state.json`, and plugin configs).
- **Shared Network**: `sub2api-network` (bridge network where `sub2api:8080`, `postgres:5432`, `redis:6379`, and `plugin-host:8088` resolve by service name).
- **Lifecycle**: Managed via `s2pctl` / `Makefile` (`make plugin-list`, `make plugin-enable`, `make plugin-disable`, `make plugin-install`, `make plugin-uninstall`, `make plugin-pack`) without modifying or restarting the official Sub2API container.
