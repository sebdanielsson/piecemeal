import { useState, type FormEvent } from "react";
import type { Torrent } from "@/api/types";
import { LimitInput } from "@/components/form/limit-input";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { plural } from "@/lib/format";
import { useTorrentAction, type TorrentActionInput } from "@/lib/mutations";

/** The limit every torrent shares, or undefined when they differ. */
function sharedLimit(torrents: Torrent[], get: (t: Torrent) => number): number | undefined {
  const first = torrents[0];
  return first && torrents.every((t) => get(t) === get(first)) ? get(first) : undefined;
}

/**
 * Sets the selected torrents' own download and upload limits. A limit the
 * torrents don't share is left as it is unless it's edited.
 */
export function LimitsDialog({
  torrents,
  open,
  onOpenChange,
}: {
  torrents: Torrent[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const sharedDown = sharedLimit(torrents, (t) => t.downloadLimit);
  const sharedUp = sharedLimit(torrents, (t) => t.uploadLimit);
  const [down, setDown] = useState<number | null>(null);
  const [up, setUp] = useState<number | null>(null);
  const action = useTorrentAction();
  const close = (next: boolean) => {
    if (!next) {
      setDown(null);
      setUp(null);
    }
    onOpenChange(next);
  };
  const downChanged = down !== null && down !== sharedDown;
  const upChanged = up !== null && up !== sharedUp;
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const input: TorrentActionInput = { action: "setLimits", hashes: torrents.map((t) => t.hash) };
    if (downChanged) {
      input.downloadLimit = down;
    }
    if (upChanged) {
      input.uploadLimit = up;
    }
    try {
      await action.mutateAsync(input);
      close(false);
    } catch {
      // The mutation shows the error; the dialog stays open.
    }
  };
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent>
        <form onSubmit={(e) => void submit(e)} className="grid gap-6">
          <DialogHeader>
            <DialogTitle>Speed limits</DialogTitle>
            <DialogDescription>
              {torrents.length === 1
                ? "Limits this torrent."
                : `Limits each of ${plural(torrents.length, "torrent")} on its own.`}{" "}
              The global limits apply as well.
            </DialogDescription>
          </DialogHeader>
          <Field>
            <FieldLabel htmlFor="limits-download">Download limit</FieldLabel>
            <LimitInput id="limits-download" value={down ?? sharedDown ?? 0} onChange={setDown} />
            {sharedDown === undefined && down === null && (
              <FieldDescription>The torrents have different limits.</FieldDescription>
            )}
          </Field>
          <Field>
            <FieldLabel htmlFor="limits-upload">Upload limit</FieldLabel>
            <LimitInput id="limits-upload" value={up ?? sharedUp ?? 0} onChange={setUp} />
            {sharedUp === undefined && up === null && (
              <FieldDescription>The torrents have different limits.</FieldDescription>
            )}
          </Field>
          <DialogFooter>
            <Button
              type="submit"
              size="sm"
              disabled={(!downChanged && !upChanged) || action.isPending}
            >
              Save
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
