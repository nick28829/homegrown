# Changelog

## 0.1.0 (2026-12-30)


### Features

* add a web interface ([9777396](https://github.com/nick28829/homegrown/commit/9777396da1c1797cda4f6ba6aab86ff1ef9724a6))
* add encrypted secrets and logins for private images ([7bd9dc5](https://github.com/nick28829/homegrown/commit/7bd9dc578b30431c4fe5c58980d0acf794fe627a))
* add homegrown binary with version command ([c0e3d12](https://github.com/nick28829/homegrown/commit/c0e3d122c8f268d5fa9b8ca9cf583461acb22b88))
* add join tokens and garden certificates ([9983458](https://github.com/nick28829/homegrown/commit/99834581901b6df1c2117594abc3637ec0dba859))
* add projects, users, roles and an audit log ([b5175d9](https://github.com/nick28829/homegrown/commit/b5175d9c4dc5e8bc4b7e7bd238b01fbe117c9791))
* add volumes and scheduled tasks ([62ac732](https://github.com/nick28829/homegrown/commit/62ac7325b84950cbc4535904c8d66443c65d7b3a))
* **agent:** keep each server connected to its garden ([bd774b7](https://github.com/nick28829/homegrown/commit/bd774b74d47f0cfcc6eba32a9e7526dc0478c1ba))
* build the commands for macOS ([ade2c2c](https://github.com/nick28829/homegrown/commit/ade2c2cc4ea06d3bd4ed820982cbd1ec12a364f4))
* **cli:** create, join and inspect a garden ([739e34e](https://github.com/nick28829/homegrown/commit/739e34e0b29a53432133d7ddcd2d522881d7db2c))
* **control:** run the control plane on 1, 3 or 5 servers ([fc0c8b9](https://github.com/nick28829/homegrown/commit/fc0c8b9343dab208b50dba6e1f8b97bcb7bb1691))
* **control:** schedule containers across the garden ([5b65622](https://github.com/nick28829/homegrown/commit/5b65622aa7f0c186e77625507ca3af090a05c3ce))
* deploy apps on the garden ([f0be4c5](https://github.com/nick28829/homegrown/commit/f0be4c56e875f67096fc1c9f01240e0767350ec2))
* **gateway:** pass HTTPS requests on to apps ([6d20e84](https://github.com/nick28829/homegrown/commit/6d20e8452fc0d148695b94444be0a271d9f31ea0))
* keep connections waiting while the agent restarts ([11ed4b3](https://github.com/nick28829/homegrown/commit/11ed4b3b704ed5d2eb5ea2bbdae92963dcc9f99a))
* **network:** connect servers through WireGuard ([addc462](https://github.com/nick28829/homegrown/commit/addc462a24c410e05cd5dabfc5d25234d451d890))
* **packaging:** install the service and automatic security updates ([d9a357f](https://github.com/nick28829/homegrown/commit/d9a357f7bdca2988d36b4b26832537700419873b))
* renew server certificates and recover lost gardens ([a742582](https://github.com/nick28829/homegrown/commit/a742582655476506ae6e448e7abf280cf1476dbd))
* serve apps over HTTPS under their own domains ([fb4ea96](https://github.com/nick28829/homegrown/commit/fb4ea96a0e520cf88b007571505b699447905579))
* sign in with a second factor and from browsers ([5c356d2](https://github.com/nick28829/homegrown/commit/5c356d215306584019a83ccac33e08ca98df6517))
* **workload:** run containers with containerd ([2f3cec7](https://github.com/nick28829/homegrown/commit/2f3cec7a170a469f7b9034f83d429b3227b4bbce))


### Bug Fixes

* **control:** remove a leading server completely ([2b8a6d7](https://github.com/nick28829/homegrown/commit/2b8a6d7a7cfb1241a90cde0a431c91d9d09bf832))
* remove the firewall rules when a server leaves its garden ([10c8802](https://github.com/nick28829/homegrown/commit/10c8802dea34695d06e5a7a4f5381b9f0fb734e2))
* stop at once when nobody connects ([d370a6c](https://github.com/nick28829/homegrown/commit/d370a6c43a80436016d17e9e577458a37eebdfb3))
