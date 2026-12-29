FROM node:22-alpine
RUN mkdir -p /data && chown node:node /data
COPY --chown=node:node skills/o11y-blueprint/ /opt/o11y-blueprint/
USER node
WORKDIR /data
EXPOSE 4173
ENV O11Y_LISTEN_HOST=0.0.0.0
ENTRYPOINT ["node", "/opt/o11y-blueprint/scripts/cli.js"]
CMD ["serve", "--port", "4173", "--db", "/data/.o11y-blueprint/workspace.db"]
