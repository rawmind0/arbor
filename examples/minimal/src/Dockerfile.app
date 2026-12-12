# App layer: arbor passes --build-arg BASE=<its parent's tag> and tags it
# base_app (its parent's name, "_" and its own key).
# By hand: docker build -t acme/base_app:1.0.2 --build-arg BASE=acme/base:1.0.2 -f examples/minimal/src/Dockerfile.app examples/minimal/src
ARG BASE
FROM ${BASE}

ENV APP_ENV=production
CMD ["sh", "-c", "echo app running in ${APP_ENV}"]
