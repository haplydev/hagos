// The agentctl extension for pi. agentctl keeps it in ~/.pi/agent/extensions
// (from pi-extension/agentctl.ts in the agentctl repo), up to date with the
// agentctl build. It has no imports, so it loads in any pi build.
//
// /destroy runs `agentctl destroy` in the session's folder, so the user can
// destroy the worktree without a turn of the model. agentctl starts the
// removal and returns at once; about 8 seconds later it closes the Herdr
// workspace, and this session with it.

// The flags /destroy passes on to agentctl destroy. A name is not taken:
// /destroy is for the worktree the session runs in.
const flags = new Set(["--force", "--keep-branch", "--dry-run", "-n"]);

const usage = "Usage: /destroy [--force] [--keep-branch] [--dry-run]";

export default function (pi: any) {
	// agentctl sets it for the agents it starts (startAgent in main.go).
	if (!process.env.AGENTCTL_WORKTREE) return;

	pi.registerCommand("destroy", {
		description: "Destroy this agentctl worktree (agentctl destroy), without asking the model",
		handler: async (input: string, ctx: any) => {
			const args = (input ?? "").split(/\s+/).filter(Boolean);
			const bad = args.filter((a) => !flags.has(a));
			if (bad.length > 0) {
				ctx.ui.notify(`Unknown: ${bad.join(" ")}\n${usage}`, "error");
				return;
			}
			try {
				const out = await pi.exec("agentctl", ["destroy", ...args], { cwd: ctx.cwd, timeout: 60_000 });
				let text = [out.stdout, out.stderr].map((s: string) => s.trim()).filter(Boolean).join("\n");
				if (out.code !== 0 && !args.includes("--force") && /would be lost/.test(text)) {
					text += "\nTo destroy it anyway: /destroy --force";
				}
				if (!text) text = out.code === 0 ? "Done." : `agentctl destroy failed (exit ${out.code}).`;
				ctx.ui.notify(text, out.code === 0 ? "info" : "error");
			} catch (err) {
				ctx.ui.notify(`Could not run agentctl destroy: ${err instanceof Error ? err.message : String(err)}`, "error");
			}
		},
	});
}
