import { render, screen as page, waitFor } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import { screen } from "./screen";

beforeEach(() => sessionStorage.clear());

it("shows a screen once its code has loaded", async () => {
  const Page = screen(async () => () => <p>here</p>);
  render(<Page />);
  expect(await page.findByText("here")).toBeInTheDocument();
});

it("reloads once when the code is gone, then says so", async () => {
  const reload = vi.fn();
  const gone = () => Promise.reject(new Error("file is gone"));
  const First = screen(gone, reload);
  render(<First />);
  await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));

  const Second = screen(gone, reload);
  render(<Second />);
  expect(await page.findByText(/file is gone/)).toBeInTheDocument();
  expect(reload).toHaveBeenCalledTimes(1);
});
