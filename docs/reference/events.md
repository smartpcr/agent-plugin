---
title: Events
---

# Events

Generated from the event registry (event.Default) by `go -C src/harness generate ./tools/catalog`. Do not edit by hand.

| Type | Version | Traits | Cold | Fingerprint |
|---|---|---|---|---|
| `agent-preset/selected` | 1 |  |  | `sha256:6b024067f8a794ab6532228c551518ba9414063de669c665ea0300390c1d0eec` |
| `agent/inbox/spliced` | 1 |  |  | `sha256:a94d1d82be006515f3d0670e1d6e7e02caa52b31ec293c1b2aa4b37286417bc5` |
| `approval/asked` | 2 |  |  | `sha256:c4742aca3ecffcdf8390e9c17201ee56e4e7e110f531e60a7f868f957519b425` |
| `approval/decided` | 2 |  |  | `sha256:52af1ea31e16ace82fb52bc4b458932f0c9adca9c27ac5e141bc0bf4bc1da365` |
| `approval/policy` | 1 |  |  | `sha256:1ff2905f6262ce09c25634f18ab5bdcb360cc120e3b92ed6a5138a5a19db1b67` |
| `assistant/attempt` | 5 |  | stream | `sha256:23b6ab76d90fb88ee2048b1040428ef2623b02d4ef64ebfca813ed1ab27b0d38` |
| `assistant/message` | 4 | surface, no-sources | stream | `sha256:1ec01de7a565b082f13ecd065b7105d6223c576c93c9f5a16e623b1ffecfdb60` |
| `attachment/quarantined` | 1 | ignorable, rewrites |  | `sha256:aee8a535e7977977589fda56631e1558a52fec26d20c10a75729a7774a718862` |
| `attachment/recovered` | 1 | ignorable |  | `sha256:11849d1af97abadef7bd33bdd81fa9b617b8818d3cd3617b3f36d1bdabe07083` |
| `autoreview/decided` | 1 | ignorable, no-sources |  | `sha256:b5ffbafba01237aac8e720b5435b3ddd48733afce359cd09ca12003f24cdf4bc` |
| `autoreview/requested` | 1 | ignorable, no-sources |  | `sha256:4810b6849c640babef7045cb4f6e1f70953daf1b5f984f5da5a7c9f793ba9147` |
| `browser/state` | 1 | ignorable, detached |  | `sha256:9304a1a91f51572591b29757092997ecaaaccb660fd7a5ad2aaad34eba86abea` |
| `command/done` | 1 |  |  | `sha256:fa4c0e1015ce662726e38a97d825007f4429a37be5a95d85a6b38b4435b0588a` |
| `command/run` | 1 |  |  | `sha256:0d991ee7c7dbc425ac36d16d5a306f70cb558fc677a9ad9d915708695f9a0f1b` |
| `compaction/attempt` | 1 | ignorable, no-sources |  | `sha256:78b4a09e41b3bbff55ca50ed8039faee479c42eb6327292f6a662f56e432bb47` |
| `compaction/end` | 1 | ignorable, no-sources |  | `sha256:3d998404552a6b351290a038dff0f5939368f96bdfced2b1258fa8ae3aa900e7` |
| `compaction/prune` | 1 | ignorable, rewrites |  | `sha256:6607a53aca6ba3eaeeec9c3130ed1cee81c4b202bea56aee396f5cbbba44ecf1` |
| `compaction/request` | 1 | ignorable, no-sources |  | `sha256:649429c797193f6a73fe73269398b0c02f2f22a84ca3e60bb28f7dbe11066244` |
| `compaction/start` | 1 | ignorable, no-sources |  | `sha256:a1e3f89d653f030a761232ec32489d18f0442ea2da7228e6538e006fbc381c04` |
| `compaction/summary` | 1 | ignorable, no-sources |  | `sha256:d10bbb14bae58bd2fd78c27ac6d19d47ba936830d6e201ec9b0abb9158b11506` |
| `context/skipped` | 1 | ignorable, no-sources |  | `sha256:853b28644eb44bb9b21922a7d5eaafa035d754e2c53f5cce019940bfe8f60f98` |
| `deliver/present` | 1 |  |  | `sha256:206523215017f6460168132ea4f2650833c09ff582d20ebc7dfbb0c39a655916` |
| `developer/message` | 1 | surface |  | `sha256:0a45a9cc3ab72f1b017f35613329a2dd89d875f94110b3a21ff27c26958bf4ed` |
| `feedback/message-delete` | 1 | detached, queueable |  | `sha256:fb2b3e7d862cdea07215b038acf01568e335c29d7023e649b588bf2c6c97e14c` |
| `feedback/message-put` | 1 | detached, queueable |  | `sha256:b8e80e366e721835602f7a9c1ec0a2a3ec97f9fafd0fe99c952c1fd2d61fe369` |
| `feedback/record` | 1 | detached, queueable |  | `sha256:ad4084cdaaa482d0886a344790c5374f53b2a6497194f15d58efc02aa48de958` |
| `feedback/withdrawn` | 1 | detached, queueable |  | `sha256:71e4fcf64056b737c4e8b927eaa979af3afb687ddcd050be200c58575d0c4763` |
| `forge/binding` | 1 | ignorable, no-sources, detached |  | `sha256:b22af165b83467190a9f38850e87b92ccba715ae405b22c24dec4194355f6f9b` |
| `fs/observed` | 1 |  |  | `sha256:a2dd362b40ee9740e014ba1f8cd3465ec5e96badcc2ee4b537ae04814822df70` |
| `goal/change` | 1 |  |  | `sha256:4efb59f31e9f24f22a77df002ac350a8b9f5f0ce88df1a593d736f70075aa1a3` |
| `grant/created` | 1 |  |  | `sha256:567af46671d8715cfc2012b1eff987b91150f90a2b6e340cdce233bd48c72b43` |
| `grant/ended` | 1 |  |  | `sha256:abf331f61cf2ae80da51d6523b5ce26252d2008babb33aeb663c6945459c72c2` |
| `hook/invoked` | 1 | ignorable, no-sources, detached |  | `sha256:66312e6b95577d60956e5a5905f98c4ea974803f1ef77e84fc4f600b0bc944e6` |
| `hook/result` | 1 | ignorable, no-sources, detached |  | `sha256:8928f84cd9e5565bdb180e6af91abb73661e1e95e88acf6ed2db4db15600571f` |
| `image/offload` | 1 | ignorable, rewrites |  | `sha256:3f5cbc4897661416d48ab95824115d122e48a871ca18a9febc0722899b90d6dd` |
| `job/registered` | 1 |  |  | `sha256:b427b1eac86ba08511b68e911967314e6be0a440de50ffc7a4c83cbd6c0b372e` |
| `job/settled` | 1 |  |  | `sha256:1aa94644b8b237ab5c427feef3f7fc0b09e24cb157a7aa0d5e9805a5b18ff246` |
| `logupload/accepted` | 1 | ignorable, detached |  | `sha256:c19a44907a58d4a4f9db188885c7340eda9a7133a6ad16b6940173f566ffbf62` |
| `logupload/breaker-open` | 1 | ignorable, detached |  | `sha256:97463005be667e62318fff4fad7779eb08ee3bf3cffbf1460c21eeb0c96b6de0` |
| `logupload/elided` | 1 | ignorable, detached |  | `sha256:ea1e41c67b9cfc5313bc4681bf5d9895d67540a514ac0a938949d9d7d0517600` |
| `model/selection` | 1 |  |  | `sha256:f5c6eb577ff67aeea990d7af514bcea6d724bf15caed74883056ec967eaa48da` |
| `permission/preset` | 1 |  |  | `sha256:813633789afa8b20e0622b99e4cda5debd663a1790bbd3a92a27092dde028c5b` |
| `plan/mode` | 1 |  |  | `sha256:35edc5d194a5e740c0c1991143b0eba6fa9ef5dbd52a8ee9c237d699ab5a346a` |
| `plugin-host/attached` | 1 |  |  | `sha256:b04bc4db3fefc42e61f8f01bd9ef243e1803fa5905b7f784caaf100934874afd` |
| `plugin-host/detached` | 1 |  |  | `sha256:539f7b028e5961e65fa49884b49ecd9018022af256675600931b5de02a614cda` |
| `question/answered` | 1 |  |  | `sha256:2cb86a36ff9720fa0288528010e940351fdd97eb143182532a1bdb67c470e89b` |
| `question/asked` | 1 |  |  | `sha256:da6b6a01322e2a3dcd3c7f557082d53e81d606d1084fd82992b5db7db5f4876d` |
| `request/context` | 1 |  |  | `sha256:9f5b246881c61862d6112eed368e1e427444a31a7e9b2ee6ea8d19d8801213ad` |
| `request/header` | 3 |  |  | `sha256:a62c7beed0216f8254e8c410630c70c0dba72f4b5e9ddef271b1478e66d984da` |
| `sandbox/mode` | 1 |  |  | `sha256:4592ef1a6a2674693a6a6cd2187a84e08df4594f7b6f7e67f957e9168b706ede` |
| `schedule/seen` | 1 |  |  | `sha256:0cbbb0639e94e711126629308226f8735023ec97a6aa2da76a1fe52d59fae176` |
| `search/request` | 1 |  |  | `sha256:e607766333de3087808668aeeddd2c9c10a417f6f9b07a345461651eb11dc405` |
| `session-upload/authorised` | 1 | detached |  | `sha256:5d3b42b76e8fe1ff29d536851ed19dc6ecd61ee32baed67980a6ba75cab63cc3` |
| `session-upload/delivered` | 1 | detached |  | `sha256:32c3b1ad0e9cf91b4f2011794bceaf9f86f52c3d41ac0f648bd2e814ae1bc4bd` |
| `session-upload/ended` | 1 | detached |  | `sha256:97463005be667e62318fff4fad7779eb08ee3bf3cffbf1460c21eeb0c96b6de0` |
| `session/end-seed` | 1 | reserved, no-sources |  | `sha256:195c10bf93e2ff493dd9bf52803cb4f3159d3dc90ecb67bcf90a0d1d641bbca1` |
| `session/projection` | 1 | reserved, no-sources |  | `sha256:890869cde4e44b64a01f5b320208f48951f888ac2872abd7976f9b7f6eec8ec8` |
| `session/title` | 1 | no-sources, detached |  | `sha256:c4f9b72a7d0fba04849e547934e19bcb92de9e58a6430a842cafc7ee0234e497` |
| `session/title-attempt` | 1 | no-sources, detached |  | `sha256:e8e68a82a42e8d2bad3b763da5bc0b61621146ae057e348c932d158e1bbdb042` |
| `session/title-request` | 1 | no-sources, detached |  | `sha256:8c7a25eafa06f2fb6472a6f6d7702c617573d04fdea28c1119091f3cff09c8af` |
| `step/end` | 2 | no-sources |  | `sha256:1ff5f6c145bc42aa624e88165d203195161df0c02e28763304d311c24c1595e3` |
| `step/start` | 1 | no-sources |  | `sha256:febf2e23826b30ae309db16be41bdafaeb156993a2efa8b0ba190e510d6f9241` |
| `subagent/settled` | 1 | no-sources, detached |  | `sha256:3daf0484e7db9999858531db7d7929ef79f4bebcd72cf69c62f278e5e5281c7b` |
| `subagent/started` | 1 | no-sources, detached |  | `sha256:df32f899a5d7ec4d3fc92075e4de47c6d107d5fcf5811b4f89a009ce212fc6d4` |
| `system/message` | 1 | surface |  | `sha256:0a45a9cc3ab72f1b017f35613329a2dd89d875f94110b3a21ff27c26958bf4ed` |
| `team/mode` | 1 | no-sources, detached |  | `sha256:db12e0b46f68672bc69462dd32de1f5b1cf742569f0f50455fb420607156b895` |
| `team/task` | 1 | no-sources, detached |  | `sha256:b59cfa37a2ad40542380e1691140c0dd0523b0f35656ca2e186e5e7dc99be7fa` |
| `timeline/annotation` | 1 | ignorable, no-sources, detached |  | `sha256:21e83ec63870972253974637ff14563b351cba3f491e48f257c5a906b295fc2c` |
| `timeline/delivery` | 1 | ignorable, no-sources, detached |  | `sha256:48b594fecc46dcc155f3d7b93d481d466adc11514f420e606c193c599b2a7c10` |
| `timeline/priority` | 1 | ignorable, no-sources, detached |  | `sha256:ad3bc33fc9551e3937134839ddae66672e1d0ca4fdb7f90e3982af2260d4cfb6` |
| `timeline/remove` | 1 | ignorable, no-sources, detached |  | `sha256:9c0108e3fcf2f247ab75593a2791b2ac4a89cc4f0d4deecb4f935da4734991cc` |
| `timeline/reply` | 1 | ignorable, no-sources, detached |  | `sha256:6f30895af4182e87917505f2181949fb5f9243826d3de3ff4f1e43c73cc58e82` |
| `timeline/report` | 1 | ignorable, no-sources, detached |  | `sha256:3a1bc7896dc3876d358aac01c83a2d047b19b685f980695b1d6d12cf0f002627` |
| `timeline/report-attempt` | 1 | ignorable, no-sources, detached |  | `sha256:492fe173a91fe34dc8c24dee6dd4fbcfd39ac4af457fa74bec778d8ea4a41395` |
| `timeline/report-request` | 1 | ignorable, no-sources, detached |  | `sha256:49adffca74001bc3f0eda6d53dd6a4cd17081374b92b1848d4daf8d975890be2` |
| `timeline/select` | 1 | ignorable, no-sources, detached |  | `sha256:9c0108e3fcf2f247ab75593a2791b2ac4a89cc4f0d4deecb4f935da4734991cc` |
| `timeline/tree` | 1 | ignorable, no-sources, detached |  | `sha256:6c0b8cdbaefca32116f7c71281c63092b94935fe7b70106c23f8eed854ecef35` |
| `todo/write` | 1 |  |  | `sha256:1fa32b8f989bfff2edc57897f82d2a9564868b86d8bb67ac93d9c8f7e6516527` |
| `tool/call` | 1 |  |  | `sha256:d255258e30899141861c2d8e8d0cd803d8a59af63d4c4998f7342a95f75e0b36` |
| `tool/disclosed` | 1 |  |  | `sha256:38d6747c9bb763ffd730fd5010c06e69cf29ad9f30b7e5ac55dfb494baf7a0b2` |
| `tool/endpoint-call` | 1 |  |  | `sha256:29c83e71a23c584e5871712b5c4d22a45553c4c1d9a76e62c827d2bd8df2316b` |
| `tool/late-return` | 1 |  |  | `sha256:629a4c8cf5805a04163f5812fe0ad8002c1107aab6d3fc12a2d6fb8c7777cb07` |
| `tool/nested-call` | 1 |  |  | `sha256:edb727024970e7269d29e536da6cb24dabc3fe242210b58572503c5f8ff257b1` |
| `tool/nested-result` | 1 |  |  | `sha256:a480441a8ec2ff8d88d415adebfbdad5a44cda0b4996dde2f44d5e74dc9ee655` |
| `tool/repeat` | 1 |  |  | `sha256:5c8aca50aa0d4ffe6f0dd58c7ca7ac933032b39287b9163d433ddda0d0242e1e` |
| `tool/result` | 2 | surface |  | `sha256:f8d2367c143c96f8012f9e3bab8d0feb3139a111cdd17b355df8d73d9b187760` |
| `translation/outcome` | 1 | ignorable, no-sources, detached |  | `sha256:131291dd4f8b692ca7425ae4fe7bcfef906aff97dcb04930b794dbac0db73905` |
| `translation/request` | 1 | ignorable, no-sources, detached |  | `sha256:f39ce2d0a74313c500af432a984147e0ac4847822eb1298e2f54ce25ce59c6b5` |
| `turn/end` | 2 | no-sources |  | `sha256:832b302bfb87e5ae2555766763cfca718b7ae075564e899c3a55ba02fc42fec9` |
| `turn/start` | 1 | no-sources |  | `sha256:e76b840e621a2c94959cd6e174161d9e8b74f916cf0ce1198b10b23a55cc8883` |
| `user/message` | 1 | surface |  | `sha256:e13a040cc2bd93d7d6e2ebdeda222e9a63a8058c10c423065528995800cfc28e` |
| `workflow/member-end` | 1 |  |  | `sha256:a072d89d7e52dcbff66378cee2bba1e98943b3a586f897035105a8deb2a9955c` |
| `workflow/member-start` | 1 |  |  | `sha256:e511207b192ba22374544a4c4852bcab64578d9ab2b92797d4689cbac4f1daa2` |
| `workflow/run-end` | 1 |  |  | `sha256:5acfa64d9ff91fcf69a8b0d1995241589ff188c1b22f70dcde44a24c62381bd2` |
| `workflow/run-start` | 1 |  |  | `sha256:32cb1c654b7f6c1e334815982bf610cc61e55f328ce5cc275441a36a1c529fd9` |
| `workspace-root/change` | 1 |  |  | `sha256:681441d534deb9bbd0842f831092d6b5445cab46b5a0acd22cf802a06a4aa0e5` |
| `workspace/changes` | 1 |  |  | `sha256:4cde76bb95ec4ff509aaed60f4d18ba939db5893f5e13f637a647758b5f7dfc2` |
| `worktree/created` | 1 |  |  | `sha256:76dcb3bb27218450d34740e9815792ab136666d23c2efd86bc7377fba00dae82` |
| `worktree/entered` | 1 |  |  | `sha256:76dcb3bb27218450d34740e9815792ab136666d23c2efd86bc7377fba00dae82` |
| `worktree/left` | 1 |  |  | `sha256:76dcb3bb27218450d34740e9815792ab136666d23c2efd86bc7377fba00dae82` |
