#include <algorithm>
#include <chrono>
#include <cstdio>
#include <string>
#include <thread>

#include <imgui.h>
#include <imgui_impl_sdlrenderer2.h>
#include <SDL2/SDL.h>

#include "app_ui.hpp"
#include "engine_client.hpp"
#include "evdev_input.hpp"
#include "framebuffer.hpp"

int main(int argc, char** argv) {
    (void)argc;
    (void)argv;

    DisplayPresenter display;
    std::string disp_info, disp_err;
    if (!display.Init(disp_info, disp_err)) {
        std::fprintf(stderr, "[TessyClone GUI] Errore inizializzazione display: %s\n", disp_err.c_str());
        return 1;
    }

    EvdevInput input;
    input.Init(display.Width(), display.Height());

    EngineClient engine;
    std::string eng_err;
    if (!engine.Start(eng_err)) {
        std::fprintf(stderr, "[TessyClone GUI] Errore avvio motore tessyclone-engine: %s\n", eng_err.c_str());
        display.Shutdown();
        return 1;
    }

    IMGUI_CHECKVERSION();
    ImGui::CreateContext();
    ImGuiIO& io = ImGui::GetIO();
    io.IniFilename = nullptr;
    io.LogFilename = nullptr;
    io.ConfigFlags |= ImGuiConfigFlags_NavEnableKeyboard;
    io.DisplaySize = ImVec2(static_cast<float>(display.Width()), static_cast<float>(display.Height()));

    ImGui_ImplSDLRenderer2_Init(display.Renderer());

    TessyAppUI ui;
    ui.Init(display.Width(), display.Height(), &engine, disp_info, input.DeviceSummary());

    auto prev_time = std::chrono::steady_clock::now();

    while (!ui.ShouldQuit()) {
        auto now = std::chrono::steady_clock::now();
        float dt = std::chrono::duration<float>(now - prev_time).count();
        prev_time = now;
        io.DeltaTime = std::clamp(dt, 1.0f / 240.0f, 0.1f);
        io.DisplaySize = ImVec2(static_cast<float>(display.Width()), static_cast<float>(display.Height()));

        input.PollEvents(io);
        if (input.ConsumeF12Pressed()) {
            ui.TriggerEmergencyShell();
            break;
        }
        if (input.ConsumeTopologyChanged()) {
            ui.OnInputTopologyChanged(input.DeviceSummary());
        }

        EngineEvent ev;
        while (engine.PopEvent(ev)) {
            ui.OnEngineEvent(ev);
        }

        ui.PollDiskHotplug();

        ImGui_ImplSDLRenderer2_NewFrame();
        ImGui::NewFrame();

        ui.Render(display.Width(), display.Height(), input.DeviceSummary());

        ImGui::Render();
        SDL_SetRenderDrawColor(display.Renderer(), 241, 244, 248, 255);
        SDL_RenderClear(display.Renderer());
        ImGui_ImplSDLRenderer2_RenderDrawData(ImGui::GetDrawData(), display.Renderer());
        display.Present();

        // ~60 FPS loop senza consumare 100% CPU durante clonazione I/O
        std::this_thread::sleep_for(std::chrono::milliseconds(16));
    }

    bool drop_to_shell = ui.ShouldExitToShell();

    ImGui_ImplSDLRenderer2_Shutdown();
    ImGui::DestroyContext();
    engine.Stop();
    input.Shutdown();
    display.Shutdown();

    return drop_to_shell ? 42 : 0;
}
