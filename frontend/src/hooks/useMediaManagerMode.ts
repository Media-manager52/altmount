import { useCallback, useSyncExternalStore } from "react";
import { useConfig } from "./useConfig";

// The owner's choice to see every setting even though Media Manager runs
// this AltMount. Kept in the browser so it survives reloads.
const SHOW_ALL_KEY = "altmount.showAllSettings";
const CHANGE_EVENT = "altmount-show-all-settings";

// Used once the browser refused to store the choice: it then lasts until the
// page reloads.
let showAllInMemory = false;
let storageRefused = false;

function readShowAll(): boolean {
	if (storageRefused) return showAllInMemory;
	try {
		return window.localStorage.getItem(SHOW_ALL_KEY) === "true";
	} catch {
		return showAllInMemory;
	}
}

function subscribe(onChange: () => void): () => void {
	window.addEventListener("storage", onChange);
	window.addEventListener(CHANGE_EVENT, onChange);
	return () => {
		window.removeEventListener("storage", onChange);
		window.removeEventListener(CHANGE_EVENT, onChange);
	};
}

export interface MediaManagerMode {
	// Media Manager runs this AltMount (config managed_by is "media-manager").
	isManaged: boolean;
	// Hide the settings Media Manager does not use.
	simplified: boolean;
	// The configuration is still loading, so it is not known yet whether
	// Media Manager runs this AltMount.
	isLoading: boolean;
	showAll: boolean;
	setShowAll: (showAll: boolean) => void;
}

export function useMediaManagerMode(): MediaManagerMode {
	const { data: config, isLoading } = useConfig();
	const showAll = useSyncExternalStore(subscribe, readShowAll, () => false);
	const isManaged = config?.managed_by === "media-manager";

	const setShowAll = useCallback((value: boolean) => {
		showAllInMemory = value;
		try {
			window.localStorage.setItem(SHOW_ALL_KEY, value ? "true" : "false");
		} catch {
			storageRefused = true;
		}
		window.dispatchEvent(new Event(CHANGE_EVENT));
	}, []);

	return { isManaged, simplified: isManaged && !showAll, isLoading, showAll, setShowAll };
}
