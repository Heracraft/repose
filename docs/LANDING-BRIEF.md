# The landing revamp brief (owner, November 2026)

This is the reference point for the landing page revamp on branch
`landing-v2` (PR 258, DECISIONS I-1730). Every section, picture and line
is checked against it before it is shown to the owner. `LANDING.md` is
the page's standing spec; where the two disagree on what a section must
say, this brief wins and `LANDING.md` is brought in line through a
decision entry.

## The owner's words, verbatim

> That's a cute endpoint. I think first and foremost we we gotta use we gotta do mining sub-agents of course to mine one of the most recent if not the other anti-gravity CLI sessions that I just had. Um we were talking about how um what do we present to the user is that what you're talking about? Um wait wait let me think.....Anyways, there's a session where we had some good insights on um on uh what what a user would care about, you know, and or what's valuable to a user, right? But, anyways, I think one of the most important things right now is to find a list of things that are A, gonna capture the user, B that are gonna show them what value they're gonna get and C remove everything else. So I think first and foremost let's find a list of things we want to communicate to the user. You know, I'll give you off the top of my head the fact that there are snapshots, the fact that you can self-host this and put that on on any of your hardware, the fact that if you do put it on your hardware, you're your freedom to do as many sandboxes as possible for dirt cheap, almost zero. Perhaps we don't talk too much about this, but if you're doing if you have your Mac Mini, for example, you can say that you already have hardware that's very strong that can also even beat existing Asian sandboxes when it comes to builds and so forth. Make use of that, right? That could be a core part of what we are advertising: that you already have hardware that's strong enough and capable handling agents. Another part of it is your agents once they have done to their done completely, right? And once they're not working for a while, so you can have as many agents as you want, actually. You can even just stop machines. That's another thing. I think I'd want to communicate that you can have as many agents and they'll just be frozen. I think I want to introduce a concept of just a normal frost and like deep freeze when it comes to guests on our cloud service. Like if we if we it's an it's inactive for like the first six hours for example it's just like frozen and I don't know how what language to use here. I'm trying to use normal pop culture language. Let's actually think this through first and then file the ticket and then continue but if it's if it's it's not used in the first six hours then we do that and then we do the normal freeze right now where where the thing is just it takes away a CPU cores but memory is still held but if it's not inactive for like more than six hours we deep freeze it where memory is encrypted and stored on disk right so when that memory is available for multiple other agents so you can have as many agents as possible we can just de-freeze a lot of them when when you when they're not active right now right and as long as there's capacity can keep going that could be a core focus is already live on the mark where agents that are not used for long they give up their memory back which is fantastic we want to do that on cloud too so that's that's another surface um. So before we continue, one thing we will need to do is let's discuss right now, figure out the pop culture kind of talk about this, how we communicate this to the user. The difference between the two levels of freezing and how wonderful they are, and how we the two colors we use to differentiate them, and how we communicate this to user. For example, thawing makes sense, but thawing is a bit longer process, so it makes sense to say thawing is for when they've been deep deep freeze, but how do we just talk about like the normal surface level freezing? Is there a worried that's like maybe not freezing that means like becoming stiff because of cold or because of inactivity? And then what's the opposite? What's the antonym? Let's think about that. And once we're done, let's file a ticket. And notice that some of the tickets in the board have already been given orders. Like there's an ordering that has happened in the boards. We can try to slot it and find a good slot in the next set of batches.
>
> zAnyways, okay, so what's another what's another um useful? Oh agents are always on they can run for as long as they need we need to communicate this right agents are always on they can run for as long as they need and they can run on schedule they can run and wake up on webhooks so you can have all types of agents based around this you can think of some samples around cybersecurity around like incident response don't copy something we but like just make up something good and also let's keep on let's keep on a ledger of visualizations. For example this is a section where we could do really good visuals to communicate and this could be a whole section of how to use repos, right? Another part of it is development, right? It's really good for development because all your tools come in, all your logins that you choose and your secrets come in, right? Secrets management, the agent can ask you for secrets. That's something we want to communicate, right? And after we communicate that, we can communicate the earlier point where users one of the use cases could be stacked cards that unfrol on top of each other or come out and become wider right as you scroll down that you could use for development as the primary use case but you can also have all these types of agents and we can have use case you like specialized agents and then you have visualizations for that
>
> And finally, you can just attach. It's one command to attach from any machine, and you can bring in any front end that you want to use. And you can mismatch agents and subscriptions. You're not locked into a specific workflow design by your inference provider. So you can do something like cold code as the primary workforce and it has a little builder agent via deep seek and all that custom config can be brought down with every remote instance because you have full control over the machine. But then because you can just SSH and stuff like that, right? You have full control, and the agent decide has full control. Oh, yeah, this is another thing: like, it doesn't have to run without it, doesn't have to ask you for any permissions, right? By default, it just run permissionless. Like, they can just do whatever they want because if they fumble, you can just restore from snapshots
>
> Okay, now there's a great deal of verbosity in my descriptions of what the platform does, and we can definitely do memory don't want to overflow, make the page too humongous, but at the same time we don't want to condense into two liners that A, our two dance did not make sense, and B, sound like LLM slop, right? In doing this, I think we want to figure the copy, the essence, and the numbers we're putting up, and the visualizations or whatever in text as markdown files, and then we put them as copy in plain plain whatevers and we create basic visualizations, and then we iterate, iterate, iterate, iterate, and find sections where we can show instead of telling. Right, showing instead of telling is very important. We don't want to hand-hold the user, we want to communicate, but at the same time, we don't want to hammer in the idea 20,000 times. Like you tell them in the title, then you tell them the description, and you tell them in the subtext, and you tell like you don't want to do that, especially when it's unnecessary. Details that can be inferred, we can skip. That's how we can cut down on this. And after all this is done, let's in my explanations right here. Maybe you can use a sub engine right now. Let's extract learnings for agents like skills and put them as a PR to my skills skills repository. Actually, you might as well just um start a new session that has dangerous, it has the skip permissions thing and it should run in the background and it should do the thing I just told you about creating a new PR, not you, because you don't have the skip permissions

## The core proposition, read from the brief

Your coding agents get a machine of their own that keeps working when you
close the laptop. They run with full permissions, because a snapshot
undoes anything they break. The machine is yours: on your own hardware
almost for free, or on ours, as many as you like, frozen while idle. You
reach it from any frontend and fill it with any mix of agents and
subscriptions.

## What each part of the page must say

Each line below is one promise from the brief. A section is done when a
visitor gets its promise from the picture before reading the copy.

**Snapshots.** Undo for the whole disk. This is what lets agents run with
no permission prompts.

**Your hardware.** Run it on hardware you own: as many sandboxes as it
holds, close to free. A Mac mini you already have is strong enough, and
builds faster than a typical cloud sandbox.

**Unlimited agents.** Keep as many agents as you want. Idle ones freeze
and give their memory back; long-idle ones go into deep freeze (memory
encrypted on disk) and thaw when needed. Already live on the Mac; coming
to the cloud.

**Always on.** Agents run for as long as they need, on a schedule, or
woken by a webhook. Example agents: incident response, security
(invented, not copied). Development is the primary use case: your tools,
the logins you choose and your secrets come in, and an agent asks you for
a secret it lacks. Picture: stacked cards that widen as you scroll.

**No lock-in (section 04).** Four promises, in the owner's order:

1. One command to attach, from any machine you have.
2. Any frontend you want to use.
3. Mix and match agents and subscriptions. No inference provider's
   workflow owns your machine: Claude Code as the main workforce with a
   small builder agent on DeepSeek, for example.
4. Your custom config comes down to every remote machine, because you
   have full control of it (SSH and the rest). The agent has full control
   too, and runs without permission prompts by default, since a snapshot
   restores anything it fumbles.

Product truth to keep it honest: run and attach copy `~/.claude`
(`CLAUDE.md`, `settings.json`, `skills/`, `agents/`, `commands/`, hook
scripts) and the other agents' MCP servers and logins (docs/agents).
Claude Code runs in bypass permissions mode on every machine; opencode,
Gemini CLI and pi keep their own prompts unless configured. Claude Desktop
and T3 Code connect over the machine's SSH host, not through
`repose attach`.

## How the page talks

- Show, don't tell. Near-zero words in a picture: a picture a visitor has
  to decode has failed.
- Say each thing once. No title, description and subtext repeating one
  idea.
- Skip details a visitor can infer.
- Never two-liners that make no sense or read as generated filler.
- Work method: copy, essence, numbers and picture ideas as markdown
  first, then plain copy and basic pictures, then iterate.
