import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "@/lib/api/client";
import type {
  ComposeApplyResult,
  ComposePlan,
  ComposePlanRequest,
  ResolvedPlan,
} from "@/lib/api/compose-import";
import {
  useApplyComposeImport,
  usePlanComposeImport,
} from "@/lib/hooks/use-compose-import";
import {
  answeredRequest,
  carryForward,
  MAX_REQUEST_BYTES,
  planRequest,
  requestBytes,
  type ImportAnswers,
  type ImportInputs,
} from "./logic";

export interface Planned {
  plan: ComposePlan;
  resolved: ResolvedPlan;
}

export interface SessionError {
  message: string;
  /** Another import holds the planning slot: the same request can be sent again. */
  busy?: boolean;
  /** The busy request was an import, not a preview. */
  importing?: boolean;
  /** No verdict on an import: it may have been saved. */
  unknown?: boolean;
}

const NO_ANSWERS: ImportAnswers = { choices: {}, allowlists: {} };
const TOO_LARGE =
  "The compose file, .env and files are larger than 1 MiB together.";
const BUSY = "Another import is being planned.";
const MAY_HAVE_SAVED =
  "The import may have been saved. Check the project list before trying again.";
/** Waits before a background preview gives up on a busy server. */
export const BUSY_BACKOFF_MS = [500, 1000, 2000, 4000];

function describe(err: unknown): SessionError {
  if (err instanceof ApiError && err.status === 429)
    return { message: BUSY, busy: true };
  return { message: err instanceof Error ? err.message : String(err) };
}

/**
 * The wizard's state: what was sent, the plan it produced and the answers given.
 * Every change plans again after a pause, and only the newest request may land.
 * It is all component state, never storage: it holds secrets.
 */
export function useImportSession(projectId?: string) {
  const { mutateAsync: sendPlan } = usePlanComposeImport();
  const { mutateAsync: sendApply } = useApplyComposeImport();

  const [inputs, setInputs] = useState<ImportInputs>({
    compose: "",
    env: "",
    files: {},
    profiles: [],
    projectId,
    projectName: "",
  });
  const [answers, setAnswers] = useState<ImportAnswers>(NO_ANSWERS);
  const [planned, setPlanned] = useState<Planned | null>(null);
  /** File key -> the service that first asked, so its box outlives the question. */
  const [fileOwners, setFileOwners] = useState<Record<string, string>>({});
  /** The plan on screen does not yet reflect what was last typed or picked. */
  const [stale, setStale] = useState(false);
  const [working, setWorking] = useState(false);
  // Its own flag: a preview finishing must not re-arm Import during an import.
  const [applying, setApplying] = useState(false);
  const [error, setError] = useState<SessionError | null>(null);
  const [result, setResult] = useState<ComposeApplyResult | null>(null);

  const inputsRef = useRef(inputs);
  const answersRef = useRef(answers);
  const plannedRef = useRef(planned);
  const seq = useRef(0);
  const timer = useRef<number | undefined>(undefined);
  // A change to the inputs still waiting on a new offered plan and digest.
  const needsOffer = useRef(true);

  useEffect(
    () => () => {
      window.clearTimeout(timer.current);
      seq.current++;
    },
    [],
  );

  /** Plans with what the refs hold. null: superseded, or it failed. */
  const run = useCallback(
    async (quiet: boolean): Promise<ComposePlan | null> => {
      window.clearTimeout(timer.current);
      const mine = ++seq.current;
      const current = () => mine === seq.current;
      setStale(true);
      setWorking(true);
      setError(null);

      const send = async (req: ComposePlanRequest) => {
        if (requestBytes(req) > MAX_REQUEST_BYTES) throw new Error(TOO_LARGE);
        for (let attempt = 0; ; attempt++) {
          try {
            return await sendPlan(req);
          } catch (err) {
            const wait = BUSY_BACKOFF_MS[attempt];
            const busy = err instanceof ApiError && err.status === 429;
            if (!quiet || !busy || wait === undefined || !current()) throw err;
            await new Promise((r) => window.setTimeout(r, wait));
            if (!current()) throw err;
          }
        }
      };

      try {
        const sent = inputsRef.current;
        let offered = plannedRef.current?.plan;
        let response: ComposePlan | undefined;
        if (needsOffer.current || !offered) {
          const answered = Object.keys(answersRef.current.choices).length > 0;
          // Without answers one request gives both halves.
          response = await send(
            answered
              ? planRequest(sent)
              : { ...planRequest(sent), choices: {} },
          );
          offered = response;
          if (answered) response = undefined;
        }
        if (!current()) return null;
        const carried = carryForward(answersRef.current, offered);
        response ??= await send(answeredRequest(sent, offered, carried));
        // The server moved between the two: take its new offer.
        if (response.digest !== offered.digest) offered = response;
        if (!current()) return null;
        if (!response.resolved) throw new Error("The server sent no preview.");

        const { resolved, ...plan } = response;
        const next = {
          plan: offered === response ? plan : offered,
          resolved,
        };
        const kept = carryForward(answersRef.current, next.plan);
        needsOffer.current = false;
        answersRef.current = kept;
        plannedRef.current = next;
        setAnswers(kept);
        setPlanned(next);
        setFileOwners((owners) => {
          const out = { ...owners };
          for (const item of next.plan.items) {
            if (item.file) out[item.file] ??= item.service;
          }
          return out;
        });
        setStale(false);
        setWorking(false);
        return next.plan;
      } catch (err) {
        if (current()) {
          setError(describe(err));
          setWorking(false);
        }
        return null;
      }
    },
    [sendPlan],
  );

  const schedule = useCallback(
    (delay: number) => {
      window.clearTimeout(timer.current);
      seq.current++;
      setStale(true);
      timer.current = window.setTimeout(() => void run(true), delay);
    },
    [run],
  );

  const changeInputs = (patch: Partial<ImportInputs>, delay: number) => {
    inputsRef.current = { ...inputsRef.current, ...patch };
    setInputs(inputsRef.current);
    needsOffer.current = true;
    schedule(delay);
  };

  const changeAnswers = (next: ImportAnswers, delay: number) => {
    answersRef.current = next;
    setAnswers(next);
    schedule(delay);
  };

  /** Plans the source step's fields now. */
  const plan = (patch: Partial<ImportInputs>) => {
    inputsRef.current = { ...inputsRef.current, ...patch };
    setInputs(inputsRef.current);
    needsOffer.current = true;
    return run(false);
  };

  const apply = async () => {
    const current = plannedRef.current;
    if (!current) return;
    const req = {
      ...answeredRequest(inputsRef.current, current.plan, answersRef.current),
      plan_digest: current.plan.digest,
    };
    if (requestBytes(req) > MAX_REQUEST_BYTES) {
      setError({ message: TOO_LARGE });
      return;
    }
    setError(null);
    setApplying(true);
    try {
      setResult(await sendApply(req));
    } catch (err) {
      // A 5xx, like no answer at all, can follow a commit: a second try would
      // import everything twice.
      if (!(err instanceof ApiError) || err.status >= 500) {
        setError({
          message: `${describe(err).message.replace(/\.$/, "")}. ${MAY_HAVE_SAVED}`,
          unknown: true,
        });
        return;
      }
      if (err.status === 409) {
        needsOffer.current = true;
        if (await run(false)) {
          setError({
            message: `${err.message}. Nothing was saved, and it was planned again: check it and import.`,
          });
        }
        return;
      }
      const failed = describe(err);
      const said = failed.message.includes("nothing was saved");
      setError({
        ...failed,
        importing: true,
        message: said
          ? failed.message
          : `${failed.message.replace(/\.$/, "")}. Nothing was saved.`,
      });
    } finally {
      setApplying(false);
    }
  };

  return {
    inputs,
    answers,
    planned,
    fileOwners,
    stale,
    working,
    applying,
    error,
    result,
    plan,
    apply,
    retry: () => void (error?.importing ? apply() : run(false)),
    setChoice: (id: string, option: string) =>
      changeAnswers(
        {
          ...answersRef.current,
          choices: { ...answersRef.current.choices, [id]: option },
        },
        300,
      ),
    setAllowlist: (id: string, text: string) =>
      changeAnswers(
        {
          ...answersRef.current,
          allowlists: { ...answersRef.current.allowlists, [id]: text },
        },
        500,
      ),
    setFile: (file: string, content: string) =>
      changeInputs(
        { files: { ...inputsRef.current.files, [file]: content } },
        700,
      ),
    setProfiles: (profiles: string[]) => changeInputs({ profiles }, 300),
  };
}

export type ImportSession = ReturnType<typeof useImportSession>;
