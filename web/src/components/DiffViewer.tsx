interface DiffViewerProps {
  content: string;
}

export function DiffViewer({ content }: DiffViewerProps) {
  const lines = content.split('\n');
  return (
    <pre
      className="font-mono-code mt-2 max-h-72 overflow-auto rounded-lg border p-3 text-xs leading-relaxed whitespace-pre-wrap break-words"
      style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
    >
      {lines.map((line, i) => {
        let color = 'var(--text-primary)';
        let bg = 'transparent';
        if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('@@')) {
          color = '#60a5fa';
        } else if (line.startsWith('+')) {
          color = '#4ade80';
          bg = 'rgba(34, 197, 94, 0.08)';
        } else if (line.startsWith('-')) {
          color = '#f87171';
          bg = 'rgba(239, 68, 68, 0.08)';
        }
        return (
          <div key={i} style={{ color, backgroundColor: bg }}>
            {line || ' '}
          </div>
        );
      })}
    </pre>
  );
}

