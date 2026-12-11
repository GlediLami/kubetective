# Dockerfile for Glama's automated MCP checks (glama.ai). Pasted into the
# Glama admin page, kept here so it is versioned. Not used by any build.
# The placeholder kubeconfig lets the server start and list its tools
# without a real cluster. Tool calls that need a cluster fail, as expected.
FROM ghcr.io/gledilami/kubetective:latest AS bin

FROM debian:bookworm-slim
COPY --from=bin /usr/local/bin/kubetective /usr/local/bin/kubetective
RUN mkdir -p /root/.kube && printf '%s\n' \
  'apiVersion: v1' \
  'kind: Config' \
  'clusters: [{name: none, cluster: {server: "https://127.0.0.1:1"}}]' \
  'users: [{name: none, user: {}}]' \
  'contexts: [{name: none, context: {cluster: none, user: none}}]' \
  'current-context: none' > /root/.kube/config
ENV KUBECONFIG=/root/.kube/config
ENTRYPOINT ["kubetective", "mcp"]
