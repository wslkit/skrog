# Local AI models with `docker model`

Run large language models on your own machine, on the GPU, with the same
`docker model` commands Docker Desktop has, and an OpenAI-compatible API on
`localhost`:

```
skrog cli install                      # includes the docker model plugin
skrog enable-gpu                       # NVIDIA: CUDA in containers
docker model install-runner --gpu cuda
docker model run ai/smollm2 "What is a container, in one sentence?"
```

`docker model` is the client for **Docker Model Runner**. On Docker Desktop,
the runner is built into the app. On a plain Docker Engine such as Skrog's,
the runner is an ordinary container that `install-runner` starts, and the
plugin talks to it on `localhost:12434`. Nothing about it is Desktop-specific,
which is why it works here unchanged.

## Setting it up

1. **The plugin.** `skrog cli install` installs `docker-model.exe` beside
   compose and buildx. Upstream publishes no Windows build of it, so Skrog
   builds it from source; see [where each binary comes
   from](docker-cli.md#docker-model-built-here-on-both).
2. **The GPU** (optional, but this is what makes models fast). On an NVIDIA
   machine, `skrog enable-gpu`; see [GPU access](gpu.md).
3. **The runner.**

   ```
   docker model install-runner --gpu cuda     # or without --gpu: CPU only
   docker model status                        # llama.cpp: Running
   ```

   The runner image is several GB the first time. Models live in a volume,
   `docker-model-runner-models`, so they survive runner reinstalls.

## Using it

```
docker model pull ai/smollm2
docker model run ai/smollm2 "Say hi"
docker model list
```

Models come from Docker Hub's [`ai/` namespace](https://hub.docker.com/u/ai).

### The OpenAI-compatible API

Any tool that speaks the OpenAI API can use the runner. Point it at
`http://localhost:12434/engines/v1`:

```
curl http://localhost:12434/engines/v1/chat/completions -H "Content-Type: application/json" -d "{\"model\":\"ai/smollm2\",\"messages\":[{\"role\":\"user\",\"content\":\"Say hi\"}]}"
```

From another container, use `http://172.17.0.1:12434/engines/v1`, the bridge
gateway, where `install-runner` also listens.

## What was tested

On Windows 11 with an NVIDIA RTX A1000, WSL in mirrored networking, plugin
v1.2.10:

| Step | Result |
| --- | --- |
| `install-runner --gpu cuda` | runner container healthy, llama.cpp backend running |
| `pull ai/smollm2`, `run` | answers in about 4 s, including loading the model |
| OpenAI endpoint from Windows | answers |
| GPU | the runner reports GPU support, and the model uses GPU memory |

`--gpu cuda` asks for the GPU the way `docker run --gpus all` does, which
Skrog routes to its NVIDIA CDI spec, so nothing beyond `enable-gpu` is needed.

**Not tested:** `--gpu vulkan` (Intel and AMD through Vulkan) and
`--gpu rocm`. Vulkan under WSL would go through Mesa's Vulkan-on-D3D12 driver,
which the [D3D12 device](gpu.md#graphics-and-video-on-any-gpu) does not cover
yet.

## Mirrored networking

`install-runner` publishes its API on `127.0.0.1:12434`, so only this machine
reaches it. Under WSL's mirrored networking, ports published that way used to
be unreachable from Windows, and the first `install-runner` ended with
`standalone model runner took too long to initialize` even though the runner
was healthy. Skrog fixes that on every engine start
([#597](https://github.com/wslkit/skrog/issues/597)); see [loopback ports
reached from Windows](vpn.md#loopback-ports-reached-from-windows). Don't work
around it with `--host 0.0.0.0`: the API has no authentication, and that
publishes it beyond this machine.

## Removing it

```
docker model uninstall-runner            # keeps downloaded models
docker model uninstall-runner --models   # removes them too
```

`skrog cli uninstall` removes the plugin with the rest of the bundled tools.
