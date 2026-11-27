# Week 3 image. Single stage on purpose: it rebuilds the whole module on every
# push and ships the Go toolchain, which is fine while the host has spare disk
# and wrong for a real release pipeline. Multi-stage is a week 5 task.
FROM golang:1.24

WORKDIR /src

COPY . .

RUN go build -o /tally-api ./cmd/api

EXPOSE 8080

CMD ["/tally-api"]
