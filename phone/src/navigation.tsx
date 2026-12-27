import { createStackHistory, useStackHistory } from '@devmoods/ui';

import { agentLink } from './model';

export function route(hash: string) {
  try {
    const agent = hash.match(/^#a\/([^/]+)(?:\/(pr|diff))?$/);
    if (agent) {
      // of: a page about the agent, over its own.
      return { pane: decodeURIComponent(agent[1]), of: agent[2] };
    }
    const stream = hash.match(/^#w\/([^/]+)$/);
    if (stream) {
      return { workstream: decodeURIComponent(stream[1]) };
    }
    if (hash === '#merged') {
      return { merged: true };
    }
    const issues = hash.match(/^#issues(?:\/(.+))?$/);
    if (issues) {
      return { repo: decodeURIComponent(issues[1] || '') };
    }
    if (hash.startsWith('#repeat/')) {
      return { repeat: decodeURIComponent(hash.slice(8)) };
    }
  } catch {
    /* A malformed deep link goes home. */
  }
  return {};
}

// The open pages, in the URL.
export const pages = createStackHistory({
  // A link to a PR or diff goes back to its agent.
  parent(path) {
    const { pane, of } = route(path);
    return pane && of ? agentLink(pane) : undefined;
  },
});

export function useNavigation() {
  const { path, entries, animate } = useStackHistory(pages);
  const { repeat, merged } = route(path);
  const routes = entries
    .map((entry) => ({ ...entry, ...route(entry.path) }))
    .filter(
      (page) =>
        page.pane || page.workstream || page.merged || page.repo !== undefined,
    )
    // first: nothing to go back to, as the list opened it. The merged PRs and
    // all issues open from New work, which has no entry of its own.
    // Its path is its key, so a tap in the list on the agent that is open
    // closes the PR beside it and leaves the agent's page as it is.
    .map((page, i) => ({
      ...page,
      key: i === 0 ? page.path : page.key,
      first: i === 0 && !page.merged && page.repo !== '',
    }));
  return { path, routes, repeat, merged, animate };
}

// Handle in-app links only. Returns the page it went to. With wide, links
// outside the pages (the list, a sheet) start a new trail. With beside, a page
// about the agent is open beside it, and a link to another one replaces it.
export function follow(event: React.MouseEvent, wide: boolean, beside = false) {
  if (
    event.defaultPrevented ||
    event.metaKey ||
    event.ctrlKey ||
    event.shiftKey ||
    event.altKey ||
    event.button
  ) {
    return;
  }
  const link = (event.target as Element).closest('a');
  const hash = link?.getAttribute('href');
  if (!hash?.startsWith('#') || link?.target) {
    return;
  }
  event.preventDefault();
  const to = route(hash);
  // From the list, the pages you looked at before do not pile up under it.
  // The browser's own Back still goes to them.
  const reset = wide && !link?.closest('.navigation');
  const replace =
    !reset && beside && !!to.of && to.pane === route(location.hash).pane;
  pages.open(hash, { reset, replace });
  return hash;
}
