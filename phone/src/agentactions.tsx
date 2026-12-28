import { type ListGroupItemAction } from '@devmoods/ui';
import { LuGitPullRequest, LuTrash2 } from 'react-icons/lu';

import { api, RequestError, useAction } from './api';
import { agentLink, agentPath, type Agent } from './model';
import { pages, route } from './navigation';
import { useHub, useUI } from './ui';

// Destroys an agent, after the same questions on its page and on its row. here
// says if you are still where you asked for it: a question about it must not
// come up over another page.
export function useDestroy() {
  const { refresh } = useHub();
  const { ask, toast, fail } = useUI();

  return async (agent: Agent, here: () => boolean) => {
    const url = `${agentPath(agent.pane)}/destroy`;
    // This and the question below have the name, as you can have asked for more
    // than one agent.
    const lostText = `${agent.name} not destroyed: work would be lost`;

    if (
      !(await ask(
        `Destroy ${agent.name}?`,
        'This stops the agent, runs teardown and removes the worktree and its branch.',
        'Destroy',
        true,
      )) ||
      !here()
    ) {
      return;
    }

    let r;
    try {
      r = await api(url, {}, 30000);
    } catch (e) {
      if (!(
        e instanceof RequestError &&
        e.status === 409 &&
        Array.isArray(e.data?.lost)
      )) {
        throw e;
      }
      if (!here()) {
        fail(lostText);
        return;
      }
      if (
        !(await ask(
          `${agent.name}: work would be lost`,
          e.data.lost.join('\n'),
          'Destroy anyway',
          true,
          lostText,
        )) ||
        !here()
      ) {
        return;
      }
      r = await api(url, { force: true }, 30000);
    }
    toast(r.message);

    // Its page can be open. Its PR or diff can be beside or over it: leave that
    // one first.
    const open = () => route(location.hash).pane === agent.pane;
    if (open() && route(location.hash).of) {
      await pages.back();
    }
    if (open()) {
      void pages.back();
    }
    setTimeout(refresh, 1500);
  };
}

// What a swipe or a long press on an agent's row gives. Its page has the same.
// inPage: the row is in a page, and not in the list.
export function useAgentActions(
  agent: Agent | undefined,
  inPage: boolean,
): ListGroupItemAction[] {
  const { wide } = useHub();
  const { fail } = useUI();
  const { busy, run } = useAction(fail);
  const destroy = useDestroy();

  if (!agent) {
    return [];
  }

  const actions: ListGroupItemAction[] = [];
  if (agent.pr) {
    actions.push({
      id: 'pr',
      label: 'Open PR',
      icon: <LuGitPullRequest />,
      onSelect: () =>
        pages.open(`${agentLink(agent.pane)}/pr`, { reset: wide && !inPage }),
    });
  }
  if (!agent.main) {
    actions.push({
      id: 'destroy',
      label: 'Destroy',
      icon: <LuTrash2 />,
      intent: 'danger',
      disabled: busy,
      onSelect: () => {
        const from = location.hash;
        void run(() => destroy(agent, () => location.hash === from));
      },
    });
  }

  return actions;
}
