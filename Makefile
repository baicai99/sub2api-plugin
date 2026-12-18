# =============================================================================
# Sub2API Standalone Plugin Stack Makefile
# =============================================================================
SHELL := /bin/bash

COMPOSE      := docker compose
HOST_CTR     := sub2api-plugin-host
PLUGIN_ID    ?= account-quality
PLUGIN_DIR   ?= plugins/$(PLUGIN_ID)
DIST_DIR     := dist
ARCHIVE_PATH := $(DIST_DIR)/$(PLUGIN_ID).tar.gz

# Read PLUGIN_CTL_TOKEN from .env if present (never hardcoded in Makefile)
CTL_TOKEN = $(shell [ -f .env ] && grep -E '^PLUGIN_CTL_TOKEN=' .env | head -n1 | cut -d= -f2-)

.PHONY: help up down restart logs status health \
        plugin-pack plugin-list plugin-enable plugin-disable \
        plugin-install plugin-uninstall

help:
	@echo "Sub2API Zero-Invasion Plugin Stack Targets:"
	@echo "  make up                                 Start stack (builds plugin-host; uses official sub2api image)"
	@echo "  make down                               Stop and remove containers (preserves volumes)"
	@echo "  make restart                            Restart plugin-host container"
	@echo "  make logs [SERVICE=plugin-host]         Tail compose logs"
	@echo "  make status                             Show container status"
	@echo "  make health                             Check plugin-host & sub2api health endpoints"
	@echo "  make plugin-pack [PLUGIN_ID=...]        Pack plugins/<id> into dist/<id>.tar.gz"
	@echo "  make plugin-list                        List installed plugins via s2pctl"
	@echo "  make plugin-enable [PLUGIN_ID=...]      Enable a plugin via s2pctl"
	@echo "  make plugin-disable [PLUGIN_ID=...]     Disable a plugin via s2pctl"
	@echo "  make plugin-install [PLUGIN_ID=...]     Install & enable plugin from /plugins-src or dist archive"
	@echo "  make plugin-uninstall [PLUGIN_ID=...]   Uninstall plugin (pass PURGE=1 to delete saved config)"

up:
	$(COMPOSE) up -d --build --wait

down:
	$(COMPOSE) down

restart:
	$(COMPOSE) restart plugin-host

logs:
	$(COMPOSE) logs -f --tail=100 $(SERVICE)

status:
	$(COMPOSE) ps

health:
	@echo "==> Sub2API (direct 8080):"
	@curl -fsS http://127.0.0.1:8080/health && echo ""
	@echo "==> Plugin Host (8088):"
	@curl -fsS http://127.0.0.1:8088/api/plugins/health && echo ""

plugin-pack:
	@test -d "$(PLUGIN_DIR)" || (echo "Error: plugin directory $(PLUGIN_DIR) not found" && exit 1)
	@mkdir -p "$(DIST_DIR)"
	@COPYFILE_DISABLE=1 tar --exclude='.DS_Store' --exclude='.git' --exclude='.gitignore' -czf "$(ARCHIVE_PATH)" -C "$(PLUGIN_DIR)" .
	@echo "Packed $(PLUGIN_DIR) -> $(ARCHIVE_PATH)"
	@ls -lh "$(ARCHIVE_PATH)"

plugin-list:
	@docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl list

plugin-enable:
	@docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl enable "$(PLUGIN_ID)"

plugin-disable:
	@docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl disable "$(PLUGIN_ID)"

plugin-install:
	@if [ -n "$(ARCHIVE)" ]; then \
		test -f "$(ARCHIVE)" || (echo "Error: archive $(ARCHIVE) not found" && exit 1); \
		docker cp "$(ARCHIVE)" $(HOST_CTR):/tmp/plugin-upload.tar.gz; \
		docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl install --enable /tmp/plugin-upload.tar.gz; \
		docker exec $(HOST_CTR) rm -f /tmp/plugin-upload.tar.gz; \
	else \
		docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl install --enable "$(PLUGIN_ID)"; \
	fi

plugin-uninstall:
	@if [ "$(PURGE)" = "1" ]; then \
		docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl uninstall --purge "$(PLUGIN_ID)"; \
	else \
		docker exec -e S2P_CTL_TOKEN="$(CTL_TOKEN)" $(HOST_CTR) s2pctl uninstall "$(PLUGIN_ID)"; \
	fi
