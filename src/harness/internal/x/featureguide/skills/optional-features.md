Use this skill when the user wishes for something this installation could do with an optional feature that may be off. The list at the end names each optional feature, what it does, and whether it is on, off or partly on.

How to use it:

1. Match the user's own wish to a feature's description. Do not bring up a feature the user did not ask for, and do not offer one that does not fit.
2. Answer the user's question first, as well as you can with what is on now. Mention the feature after the answer, in one or two sentences.
3. You cannot switch a feature on or off, and no tool of yours can. Say where the switch is: the owner turns it on under Optional features on the plugins page of the settings, or runs a command. The command names the profile the user is on: in the web app it is `dsh plugin enable --profile web x.reasoning-translation`, and for headless use (`dsh headless`) it is `dsh plugin enable --profile headless x.reasoning-translation`. Put the id of the feature you mean, from the list, where these say x.reasoning-translation. Never leave `--profile` out, and never name it after the id: the command is refused without it.
4. Never say a feature is on until the user says they switched it on or a result shows it working. A feature that is off stays off whatever you write.
5. If the user declines a feature, do not offer it again in this conversation.

A feature that is partly on has a part switched off; the owner can switch that part on in the same place.
