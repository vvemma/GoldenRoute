FROM rust:1-slim-bookworm AS build
WORKDIR /src
COPY Cargo.toml Cargo.lock* ./
COPY src ./src
RUN cargo build --release --bins

FROM debian:bookworm-slim
COPY --from=build /src/target/release/goldenroute-engine /usr/local/bin/
COPY --from=build /src/target/release/engined /usr/local/bin/
ENTRYPOINT ["engined"]
