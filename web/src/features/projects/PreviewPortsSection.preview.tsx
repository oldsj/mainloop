import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useState } from 'react';
import { $api } from '@/api';
import { PreviewPortsSection } from './PreviewPortsSection';

const portsKey = (projectId: string) =>
  $api.queryOptions('get', '/projects/{project_id}/preview-ports', {
    params: { path: { project_id: projectId } }
  }).queryKey;

/**
 * One project with declared ports and one with none, seeded into the cache under the keys the
 * section reads. The stale time is infinite, so the preview makes no request.
 */
function seededClient() {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } }
  });
  client.setQueryData(portsKey('declared'), {
    ports: [
      { name: 'web', number: 3000 },
      { name: 'api', number: 8080 }
    ]
  });
  client.setQueryData(portsKey('none'), { ports: [] });
  return client;
}

export default function PreviewPortsSectionPreview() {
  const [client] = useState(seededClient);
  return (
    <QueryClientProvider client={client}>
      <div className="gap-lg p-md grid">
        <PreviewPortsSection projectId="declared" />
        <PreviewPortsSection projectId="none" />
      </div>
    </QueryClientProvider>
  );
}
